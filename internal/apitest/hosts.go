package apitest

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/regb/workitem/internal/model"
	"github.com/regb/workitem/internal/process"
)

// HostIdentities names the fixture-private directory where runwi records every
// original runtime host, including hosts whose runtime cache is later replaced.
const HostIdentities = "GO_WI_TEST_HOST_IDENTITIES"

// RecordHost records a test host before it enters wi. It never signals a process.
func RecordHost() error {
	root := os.Getenv(HostIdentities)
	if root == "" {
		return nil
	}
	info, err := process.New().Info(os.Getpid())
	if err != nil {
		return err
	}
	data, err := json.Marshal(info)
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(root, fmt.Sprintf("%d-%d.json", info.PID, info.StartTime)), data, 0600)
}

func (f *Fixture) assertHostsStopped(t testing.TB) {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join(f.Root, "host-identities", "*.json"))
	if err != nil {
		t.Error(err)
		return
	}
	var hosts []model.ProcessInfo
	for _, path := range paths {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Error(err)
			continue
		}
		var host model.ProcessInfo
		if err := json.Unmarshal(data, &host); err != nil {
			t.Error(err)
			continue
		}
		hosts = append(hosts, host)
	}
	deadline := time.Now().Add(5 * time.Second)
	for len(hosts) > 0 {
		inspector := process.New().Snapshot()
		live := hosts[:0]
		for _, host := range hosts {
			info, err := inspector.Info(host.PID)
			if os.IsNotExist(err) {
				continue
			}
			if err != nil {
				t.Errorf("inspect fixture host %d: %v", host.PID, err)
				continue
			}
			if info.State != "Z" && info.StartedAs(host.StartTime) {
				live = append(live, host)
			}
		}
		hosts = live
		if len(hosts) == 0 {
			return
		}
		if time.Now().After(deadline) {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	for _, host := range hosts {
		t.Errorf("fixture host survived teardown: pid=%d start=%d command=%s root=%s", host.PID, host.StartTime, host.Cmdline, f.Root)
	}
}
