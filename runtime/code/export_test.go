package code

// HasHostModule reports whether the runtime for caps holds a "schematic" host
// module at all.
func (e *Engine) HasHostModule(caps Caps) bool {
	rs, err := e.runtimeFor(false, caps)
	if err != nil {
		return false
	}
	return rs.rt.Module("schematic") != nil
}

// HasHostFunction reports whether the host module for caps exports name.
func (e *Engine) HasHostFunction(caps Caps, name string) bool {
	rs, err := e.runtimeFor(false, caps)
	if err != nil {
		return false
	}
	m := rs.rt.Module("schematic")
	if m == nil {
		return false
	}
	_, ok := m.ExportedFunctionDefinitions()[name]
	return ok
}

// BuildsInFlight is the number of distinct sources building or queued.
func (e *Engine) BuildsInFlight() int {
	e.b.mu.Lock()
	defer e.b.mu.Unlock()
	return len(e.b.flight)
}

// LoadedCount is the number of modules the runtimes keep loaded or loading.
func (e *Engine) LoadedCount() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	n := 0
	for _, rs := range e.rts {
		rs.mu.Lock()
		n += len(rs.mods)
		rs.mu.Unlock()
	}
	return n
}
