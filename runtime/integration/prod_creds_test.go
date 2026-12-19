package integration_test

import (
	"context"
	"sync"
)

// envCreds keeps credentials per environment, so a test can tell which
// environment a lookup asked.
type envCreds struct {
	mu    sync.Mutex
	byEnv map[string]map[string]string
	asked []string
}

func (c *envCreds) Lookup(_ context.Context, env, name string) (string, bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.asked = append(c.asked, env+"/"+name)
	v, ok := c.byEnv[env][name]
	return v, ok, nil
}
