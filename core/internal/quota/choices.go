package quota

import (
	"maps"
	"sync"
)

// Choices are the accounts chosen by provider, where one other than the
// default is. The zero value has none.
type Choices struct {
	mu       sync.RWMutex
	accounts map[string]string
}

func (c *Choices) For(provider string) string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.accounts[provider]
}

func (c *Choices) All() map[string]string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return maps.Clone(c.accounts)
}

// Set chooses account for provider, or its default when empty, and returns
// what was chosen before.
func (c *Choices) Set(provider, account string) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	old := c.accounts[provider]
	if account == "" {
		delete(c.accounts, provider)
		return old
	}
	if c.accounts == nil {
		c.accounts = map[string]string{}
	}
	c.accounts[provider] = account
	return old
}

func (c *Choices) Replace(accounts map[string]string) {
	accounts = maps.Clone(accounts)
	c.mu.Lock()
	defer c.mu.Unlock()
	c.accounts = accounts
}
