package form

// Retain deletes the entries of m whose key keep rejects.
func Retain[K comparable, V any](m map[K]V, keep func(K) bool) {
	for k := range m {
		if !keep(k) {
			delete(m, k)
		}
	}
}

// Recents remembers the IDs used last, so that state kept per block stays
// bounded: Excess names the ones beyond Max, oldest first. The caller drops
// what it can and tells Drop; an ID it could not drop (a write is still in
// flight) stays in Excess and is offered again on the next call.
type Recents struct {
	Max   int
	order []string // oldest first
}

// Touch marks id as just used.
func (r *Recents) Touch(id string) {
	r.Drop(id)
	r.order = append(r.order, id)
}

// Excess lists the IDs beyond Max, oldest first.
func (r *Recents) Excess() []string {
	if r.Max <= 0 || len(r.order) <= r.Max {
		return nil
	}
	return append([]string(nil), r.order[:len(r.order)-r.Max]...)
}

// Drop forgets id.
func (r *Recents) Drop(id string) {
	for i, o := range r.order {
		if o == id {
			r.order = append(r.order[:i], r.order[i+1:]...)
			return
		}
	}
}
