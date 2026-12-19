// Command pilot prepares a private, append-only Compose project offline.
package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "pilot:", err)
		os.Exit(1)
	}
}

var (
	slotName = regexp.MustCompile(`^[a-z][a-z0-9]{0,23}$`)
	imageRef = regexp.MustCompile(`^[a-z0-9]+([._/-][a-z0-9]+)*:[A-Za-z0-9_][A-Za-z0-9_.-]{0,127}$`)
)

type project struct {
	dir, host, domain string
	base              int
	slots             []string
	retire            string
}

func run(args []string) error {
	var p project
	f := flag.NewFlagSet("pilot", flag.ContinueOnError)
	f.SetOutput(io.Discard)
	f.StringVar(&p.domain, "domain", "", "private DNS suffix for upstream HTTPS (required outside loopback)")
	f.StringVar(&p.host, "host", "", "private IPv4 address")
	f.IntVar(&p.base, "base", 0, "landing port")
	f.StringVar(&p.dir, "out", "", "private directory")
	image := f.String("image", "", "local image with unique tag")
	f.Func("retire", "permanently retire an existing workspace slug", func(s string) error {
		if !slotName.MatchString(s) || p.retire != "" {
			return errors.New("retire one valid slot")
		}
		p.retire = s
		return nil
	})
	f.Func("slot", "opaque workspace slug", func(s string) error {
		p.slots = append(p.slots, s)
		return nil
	})
	if f.Parse(args) != nil || f.NArg() != 0 || p.dir == "" || len(p.slots) == 0 {
		return errors.New("usage: pilot -host IP [-domain DNS] -base PORT -image NAME:TAG -out DIR -slot SLUG [-slot SLUG ...] [-retire SLUG]")
	}
	ip, err := netip.ParseAddr(p.host)
	tailscale := netip.PrefixFrom(netip.AddrFrom4([4]byte{100, 64}), 10)
	if err != nil || !ip.Is4() || !(ip.IsLoopback() || tailscale.Contains(ip)) {
		return errors.New("use loopback or Tailscale IPv4")
	}
	if p.domain == "" && !ip.IsLoopback() {
		return errors.New("set -domain for HTTPS outside loopback")
	}
	if p.domain != "" {
		if len(p.domain) > 219 || !strings.Contains(p.domain, ".") {
			return errors.New("invalid DNS suffix")
		}
		label := regexp.MustCompile("^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$")
		for _, part := range strings.Split(p.domain, ".") {
			if !label.MatchString(part) {
				return errors.New("invalid DNS suffix")
			}
		}
		if last := p.domain[strings.LastIndexByte(p.domain, '.')+1:]; strings.Trim(last, "0123456789") == "" {
			return errors.New("expected DNS, not an IP")
		}
	}
	if p.base < 1024 || p.base > 65535-3*len(p.slots) {
		return errors.New("reserve unprivileged ports for landing and three per slot")
	}
	if !imageRef.MatchString(*image) || strings.HasSuffix(strings.ToLower(*image), ":latest") {
		return errors.New("specify a local image with a unique tag, not latest")
	}
	p.dir = filepath.Clean(p.dir)
	seen := map[string]bool{}
	for _, s := range p.slots {
		if !slotName.MatchString(s) || seen[s] {
			return errors.New("use unique slot slugs: lowercase letter then up to 23 lowercase letters or digits")
		}
		seen[s] = true
	}
	if p.retire != "" && !seen[p.retire] {
		return errors.New("retire an existing slot only")
	}
	return p.generate(*image)
}

type invite struct {
	Slot, Editor, Preview, Live string
	Enrollment                  string
}

func (p project) receipt(i int) invite {
	slot := p.slots[i]
	origin := func(prefix string, n int) string {
		if p.domain != "" {
			return "https://" + prefix + slot + "." + p.domain
		}
		return fmt.Sprintf("http://%s%s.localhost:%d", prefix, slot, p.base+1+3*i+n)
	}
	return invite{slot, origin("", 0), origin("preview-", 1), origin("live-", 2), "schematic invite -data /data"}
}

// Each immutable Compose snapshot pins the ordered prefix. Never adopt
// legacy password receipts or bake an enrollment code into a snapshot.
func (p project) generate(image string) (result error) {
	if err := os.Mkdir(p.dir, 0700); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	if fi, err := os.Lstat(p.dir); err != nil || fi.Mode() != os.ModeDir|0700 {
		return errors.New("use a dedicated 0700 directory, not a link")
	}
	lock := filepath.Join(p.dir, ".writing")
	if err := os.Mkdir(lock, 0700); err != nil {
		return fmt.Errorf("cannot reserve output directory: %w", err)
	}
	defer os.Remove(lock)
	files, err := os.ReadDir(p.dir)
	if err != nil {
		return err
	}
	state := map[string]string{}
	var count int
	for _, file := range files {
		if file.Name() == ".writing" {
			continue
		}
		fi, err := file.Info()
		if err != nil || fi.Mode() != 0600 {
			return errors.New("expected only private 0600 files")
		}
		data, err := os.ReadFile(filepath.Join(p.dir, file.Name()))
		if err != nil {
			return err
		}
		state[file.Name()] = string(data)
		if strings.HasPrefix(file.Name(), "invite-") {
			count++
		}
	}
	invalid := errors.New("inconsistent pilot directory: restore it or repeat the original settings and append slots only")
	if count > len(p.slots) {
		return invalid
	}
	var receipts []invite
	for i := range count {
		name := "invite-" + p.slots[i] + ".json"
		var r invite
		if json.Unmarshal([]byte(state[name]), &r) != nil || r != p.receipt(i) {
			return invalid
		}
		canonical, err := json.MarshalIndent(r, "", "  ")
		if err != nil || state[name] != string(canonical)+"\n" {
			return invalid
		}
		receipts = append(receipts, r)
		delete(state, name)
	}
	// Each snapshot references a prefix of immutable retirement records.
	// Keep receipts in their original positions even after retirement.
	retired := map[string]int{}
	for {
		name := "retired-" + strconv.Itoa(len(retired)+1)
		data, ok := state[name]
		if !ok {
			break
		}
		slug, _, _ := strings.Cut(data, ":")
		if retired[slug] != 0 || data != retirement(receipts, slug) || data == "" {
			return invalid
		}
		retired[slug] = len(retired) + 1
		delete(state, name)
	}
	complete := count == 0 && len(state) == 0
	for name, data := range state {
		var n int
		var epoch int
		if _, suffix, ok := strings.Cut(name, "+retired"); ok {
			num, _, _ := strings.Cut(suffix, "-")
			epoch, err = strconv.Atoi(num)
			if err != nil || epoch < 1 || epoch > len(retired) {
				return invalid
			}
		}
		_, after, _ := strings.Cut(data, "    image: ")
		ref, _, _ := strings.Cut(after, "\n")
		if _, err := fmt.Sscanf(name, "compose-%d", &n); err != nil || n < 1 || n > count ||
			!imageRef.MatchString(ref) || name != snapshot(n, epoch, ref) {
			return invalid
		}
		want := p.compose(ref, receipts[:n], retired, epoch)
		// Earlier snapshots inherited the image defaults. Accept only that
		// exact representation for historical, pre-retirement validation.
		if data != want && (epoch != 0 || data != legacyCompose(want)) {
			return invalid
		}
		complete = complete || n == count && epoch == len(retired)
	}
	if !complete {
		return invalid
	}
	// Roll back only our exclusive creates, including partial writes, while
	// still holding .writing. Existing receipts and retirements are immutable.
	var created []string
	defer func() {
		if result != nil {
			for _, path := range created {
				if err := os.Remove(path); err != nil {
					result = errors.Join(result, err)
				}
			}
		}
	}()
	writeNew := func(path, contents string) error {
		f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err != nil {
			return err
		}
		created = append(created, path)
		_, err = io.WriteString(f, contents)
		return errors.Join(err, f.Close())
	}
	if p.retire != "" {
		record := retirement(receipts, p.retire)
		if record == "" || count != len(p.slots) {
			return errors.New("retire an existing slot without adding slots")
		}
		if retired[p.retire] == 0 {
			retired[p.retire] = len(retired) + 1
			if err := writeNew(filepath.Join(p.dir, "retired-"+strconv.Itoa(len(retired))), record); err != nil {
				return err
			}
		}
	}
	name := snapshot(len(p.slots), len(retired), image)
	if prior, ok := state[name]; ok {
		if len(receipts) != len(p.slots) || !strings.Contains(prior, "    image: "+image+"\n") {
			return invalid
		}
		return nil
	}
	for i := count; i < len(p.slots); i++ {
		r := p.receipt(i)
		data, err := json.MarshalIndent(r, "", "  ")
		if err != nil {
			return err
		}
		if err := writeNew(filepath.Join(p.dir, "invite-"+r.Slot+".json"), string(data)+"\n"); err != nil {
			return err
		}
		receipts = append(receipts, r)
	}
	return writeNew(filepath.Join(p.dir, name), p.compose(image, receipts, retired, len(retired)))
}

func retirement(receipts []invite, slug string) string {
	for _, r := range receipts {
		if r.Slot == slug {
			return fmt.Sprintf("%s:%s\n", slug, r.Editor)
		}
	}
	return ""
}

func snapshot(n, epoch int, image string) string {
	_, tag, _ := strings.Cut(image, ":")
	if epoch > 0 {
		return fmt.Sprintf("compose-%d+retired%d-%s.yaml", n, epoch, tag)
	}
	return fmt.Sprintf("compose-%d-%s.yaml", n, tag)
}

const imageEnv = "    environment:\n      SCHEMATIC_DATA: \"/data\"\n      SCHEMATIC_ADDR: \":8080\"\n"

func legacyCompose(yaml string) string {
	return strings.ReplaceAll(strings.Replace(yaml, imageEnv, "", 1), imageEnv, "    environment:\n")
}

func (p project) compose(image string, receipts []invite, retired map[string]int, epoch int) string {
	var out, resources strings.Builder
	out.WriteString("services:\n")
	service := func(name, command, cpu, memory string) {
		fmt.Fprintf(&resources, "  %s: {}\n", name)
		fmt.Fprintf(&out, `  %s:
    image: %s
    command: ["%s"]
    pull_policy: never
    user: "65532:65532"
    restart: unless-stopped
    cpus: "%s"
    mem_limit: %s
    healthcheck:
      test: ["CMD", "/healthcheck"]
      interval: 30s
      timeout: 5s
      start_period: 60s
      retries: 3
    volumes: ["%s:/data"]
    networks: [%s]
`, name, image, command, cpu, memory, name, name)
	}
	service("landing", "landing", "0.25", "128m")
	out.WriteString(imageEnv)
	fmt.Fprintf(&out, "    ports: [\"%s:%d:8080\"]\n", p.host, p.base)
	for i, r := range receipts {
		if when := retired[r.Slot]; when != 0 && when <= epoch {
			continue
		}
		service("slot-"+r.Slot, "pilot", "1", "1g")
		port := p.base + 1 + i*3
		out.WriteString(imageEnv)
		fmt.Fprintf(&out, `      SCHEMATIC_PROJECT_NAME: "%s"
      SCHEMATIC_PILOT_HOST: "%s"
      SCHEMATIC_PILOT_PORTS: "%d,%d,%d"
      SCHEMATIC_EDITOR_ORIGIN: "%s"
      SCHEMATIC_PREVIEW_ORIGIN: "%s"
      SCHEMATIC_LIVE_ORIGIN: "%s"
    ports:
`, r.Slot, p.host, port, port+1, port+2, r.Editor, r.Preview, r.Live)
		for j := range 3 {
			fmt.Fprintf(&out, "      - \"%s:%d:%d\"\n", p.host, port+j, 9080+j)
		}
	}
	fmt.Fprintf(&out, "volumes:\n%snetworks:\n%s", resources.String(), resources.String())
	return out.String()
}
