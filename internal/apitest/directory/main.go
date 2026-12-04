// Command directory exposes the non-isolating directory driver for API tests.
package main

import (
	"context"
	"github.com/regb/workitem/internal/slotdrivers/directory"
	slotprotocol "github.com/regb/workitem/slotdriver/protocol"
	"os"
)

func main() { slotprotocol.Main(context.Background(), directory.Driver{}, os.Args[1:]) }
