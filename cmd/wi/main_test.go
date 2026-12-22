package main

import (
	"os"
	"testing"

	"github.com/regb/workitem/internal/slotdrivers/ssh/sshtest"
	"github.com/regb/workitem/internal/testutil"
)

func TestMain(m *testing.M) {
	sshtest.Prepare()
	os.Exit(testutil.RunIsolatedTests(m.Run))
}
