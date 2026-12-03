package testutil

import (
	"os"
	"strconv"
	"testing"
	"time"
)

func TestIsolationLeakChild(t *testing.T) {
	if os.Getenv("GO_WANT_WI_ISOLATION_HELPER") != "1" {
		return
	}
	if err := os.WriteFile(os.Getenv("ISOLATION_REPORT")+".pid", []byte(strconv.Itoa(os.Getpid())), 0600); err != nil {
		t.Fatal(err)
	}
	for {
		time.Sleep(time.Hour)
	}
}
