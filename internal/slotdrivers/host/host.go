// Package host is the built-in, non-isolating slot driver. Lifecycle manages
// throwaway driver metadata, not allocation or removal of Git worktrees.
package host

import (
	"github.com/regb/workitem/internal/slotdrivers/directory"
	slotprotocol "github.com/regb/workitem/slotdriver/protocol"
)

const Name = "host"

type Config = directory.Config

// Driver executes directly on the daemon's host.
type Driver struct{ directory.Driver }

var _ slotprotocol.Driver = Driver{}

func (Driver) Describe() slotprotocol.Description {
	d := (directory.Driver{}).Describe()
	// wi names the directory itself.
	d.Name, d.Settings = Name, nil
	return d
}
