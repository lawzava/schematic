package api

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"time"
)

var errDailyLimit = errors.New("daily workspace call limit reached")

// The server holds the workspace data lock for its lifetime. Serialize
// reservations across projects, not the requests that follow them.
type callBudget struct {
	mu             sync.Mutex
	path           string
	limit          int
	workspaceLimit func() int
	now            func() time.Time
}

type dailyUsage struct {
	Day   string `json:"day"`
	Calls int    `json:"calls"`
}

func (b *callBudget) read() (dailyUsage, error) {
	today := b.now().UTC().Format(time.DateOnly)
	data, err := os.ReadFile(b.path)
	if errors.Is(err, os.ErrNotExist) {
		return dailyUsage{Day: today}, nil
	}
	if err != nil {
		return dailyUsage{}, err
	}
	var u dailyUsage
	if err := json.Unmarshal(data, &u); err != nil {
		return dailyUsage{}, err
	}
	if _, err := time.Parse(time.DateOnly, u.Day); err != nil || u.Day > today || u.Calls <= 0 {
		return dailyUsage{}, errors.New("invalid call budget")
	}
	if u.Day < today {
		return dailyUsage{Day: today}, nil
	}
	return u, nil
}

func (b *callBudget) effectiveLimit() int {
	if b.workspaceLimit != nil {
		return max(0, min(b.limit, b.workspaceLimit()))
	}
	return b.limit
}

func (b *callBudget) allowance() (remaining, limit int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	limit = b.effectiveLimit()
	u, err := b.read()
	if err != nil {
		return 0, limit
	}
	return max(0, limit-u.Calls), limit
}

// Persist before dispatch. Failed and interrupted requests still count.
func (b *callBudget) reserve() error {
	b.mu.Lock()
	defer b.mu.Unlock()
	u, err := b.read()
	if err != nil {
		return err
	}
	if u.Calls >= b.effectiveLimit() {
		return errDailyLimit
	}
	u.Calls++
	dir := filepath.Dir(b.path)
	f, err := os.CreateTemp(dir, ".openai-usage-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	err = json.NewEncoder(f).Encode(u)
	if err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	if err = os.Rename(f.Name(), b.path); err != nil {
		return err
	}
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}
