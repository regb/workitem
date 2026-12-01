package daemonapi

import (
	"os"
	"path/filepath"
	"sync"

	"github.com/regb/workitem/internal/credential"
	"github.com/regb/workitem/internal/model"
)

// Command credentials are memory-only: a daemon restart invalidates them,
// independently of the item's agent runtime and any concurrent commands.
type commandCredentials struct {
	mu      sync.Mutex
	entries map[[32]byte]model.Origin
}

func (c *commandCredentials) lookup(value credential.Credential) (model.Origin, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	origin, ok := c.entries[value.Hash()]
	return origin, ok
}

func (s *Server) issueCommandCredential(itemID, jobID string, click model.Origin) (string, func(), error) {
	value, err := credential.New(credential.Item, itemID)
	if err != nil {
		return "", nil, err
	}
	dir, err := os.MkdirTemp(s.Root, ".run-")
	if err != nil {
		return "", nil, err
	}
	path := filepath.Join(dir, "credential")
	if err := credential.Write(path, value); err != nil {
		os.RemoveAll(dir)
		return "", nil, err
	}
	origin := model.Origin{Actor: model.ItemPrincipal(itemID), For: click.For, Cause: "run:" + jobID}
	c := &s.commandCredentials
	c.mu.Lock()
	if c.entries == nil {
		c.entries = make(map[[32]byte]model.Origin)
	}
	c.entries[value.Hash()] = origin
	c.mu.Unlock()
	return path, func() {
		c.mu.Lock()
		delete(c.entries, value.Hash())
		c.mu.Unlock()
		os.RemoveAll(dir)
	}, nil
}
