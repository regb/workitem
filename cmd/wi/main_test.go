package main

import (
	"os"
	"testing"

	"github.com/regb/workitem/internal/slotdrivers/kubernetes/kubetest"
	"github.com/regb/workitem/internal/slotdrivers/ssh/sshtest"
	"github.com/regb/workitem/internal/testutil"
)

func TestMain(m *testing.M) {
	if file := os.Getenv(leftServerVariable); file != "" {
		serveUntilKilled(file)
	}
	sshtest.Prepare()
	os.Exit(testutil.RunIsolatedTests(func() int { return kubetest.Main(m.Run) }))
}
