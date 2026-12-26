package kubernetes

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/creack/pty"

	"github.com/regb/workitem/internal/slotdrivers/kubernetes/kubetest"
	"github.com/regb/workitem/internal/slotdrivers/ssh/sshtest"
	"github.com/regb/workitem/internal/testutil"
	slotprotocol "github.com/regb/workitem/slotdriver/protocol"
	"github.com/regb/workitem/slotdriver/slotdrivertest"
)

// serveVariable makes the test binary serve one operation, as wi runs a
// slot driver. It is the directory of a slot's volume, or "live".
const serveVariable = "WI_TEST_KUBERNETES_SLOT_SERVE"

func TestMain(m *testing.M) {
	if dir := os.Getenv(fakeVariable); dir != "" {
		os.Exit(serveFake(dir, os.Args[1:]))
	}
	if volume := os.Getenv(serveVariable); volume != "" {
		d := Driver{}
		if volume != "live" {
			d.volume = volume
		}
		slotprotocol.Main(context.Background(), d, os.Args[len(os.Args)-1:])
	}
	sshtest.Prepare()
	os.Exit(testutil.RunIsolatedTests(func() int { return kubetest.Main(m.Run) }))
}

func encode(t *testing.T, config map[string]any) json.RawMessage {
	t.Helper()
	data, err := json.Marshal(config)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func create(t *testing.T, d Driver, config json.RawMessage, id string) slotprotocol.Slot {
	t.Helper()
	slot, err := d.Create(t.Context(), config, slotprotocol.CreateRequest{SlotID: id, Owner: "me@here", Labels: map[string]string{"wi.profile": "k8s@3"}})
	if err != nil {
		t.Fatal(err)
	}
	return slot
}

func TestConfig(t *testing.T) {
	for config, ok := range map[string]bool{
		`{"image":"box"}`: true,
		`{"image":"r.example/box@sha256:00","kubeconfig":"/k/config","context":"a b/c","namespace":"team-a","service_account":"agent","image_pull_secrets":["pull"],"pull":"missing","node_selector":{"kubernetes.io/arch":"arm64"},"tolerations":[{"key":"k","value":"v","effect":"NoSchedule"},{"operator":"Exists"}],"cpus":2,"memory":"2Gi","storage":"20Gi","cpus_limit":"1500m","memory_limit":"4Gi","storage_limit":"40Gi","runtime_class":"gvisor","kubectl":"/bin/kubectl"}`: true,
		`{"image":"box","cpus":0.5}`:                                        true,
		`{}`:                                                                false,
		``:                                                                  false,
		`{"image":"-box"}`:                                                  false,
		`{"image":"box","unknown":1}`:                                       false,
		`{"image":"box","kubeconfig":"config"}`:                             false,
		`{"image":"box","context":"--server=x"}`:                            false,
		`{"image":"box","namespace":"Team"}`:                                false,
		`{"image":"box","pull":"sometimes"}`:                                false,
		`{"image":"box","cpus":"lots"}`:                                     false,
		`{"image":"box","storage":"big"}`:                                   false,
		`{"image":"box","memory":-1}`:                                       false,
		`{"image":"box","service_account":"a b"}`:                           false,
		`{"image":"box","image_pull_secrets":[""]}`:                         false,
		`{"image":"box","node_selector":{"a b":"c"}}`:                       false,
		`{"image":"box","tolerations":[{"value":"v"}]}`:                     false,
		`{"image":"box","tolerations":[{"key":"k","effect":"Never"}]}`:      false,
		`{"image":"box","tolerations":[{"key":"k","seconds":3}]}`:           false,
		`{"image":"box","tolerations":[{"operator":"Exists","value":"v"}]}`: false,
	} {
		if err := (Driver{}).ValidateConfig(t.Context(), json.RawMessage(config)); (err == nil) != ok {
			t.Errorf("%s: %v", config, err)
		}
	}
}

func TestConformance(t *testing.T) {
	f, d, config := newFake(t)
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	slotdrivertest.Run(t, slotdrivertest.Suite{Command: []string{self}, Config: encode(t, config), Env: append(os.Environ(), serveVariable+"="+d.volume)})
	if left := f.pods(); len(left) != 0 {
		t.Fatalf("left %v", left)
	}
}

func TestManifest(t *testing.T) {
	f, d, config := newFake(t)
	for key, value := range map[string]any{
		"image_pull_secrets": []string{"pull"}, "pull": "never", "node_selector": map[string]string{"disk": "ssd"},
		"tolerations": []object{{"key": "agents", "operator": "Exists"}}, "cpus": 1, "memory": "1Gi", "storage": "10Gi", "memory_limit": "2Gi", "storage_limit": "20Gi", "runtime_class": "gvisor",
	} {
		config[key] = value
	}
	slot := create(t, d, encode(t, config), "one")
	var p struct {
		Metadata struct{ Labels, Annotations map[string]string }
		Spec     struct {
			RestartPolicy, RuntimeClassName, ServiceAccountName string
			AutomountServiceAccountToken                        *bool
			NodeSelector                                        map[string]string
			ImagePullSecrets, Tolerations                       []object
			Containers                                          []struct {
				ImagePullPolicy string
				Resources       object
				Env             []object
				SecurityContext struct{ AllowPrivilegeEscalation *bool }
			}
		}
	}
	if err := json.Unmarshal([]byte(f.read("manifest")), &p); err != nil {
		t.Fatal(err)
	}
	c := p.Spec.Containers[0]
	if p.Spec.RestartPolicy != "Never" || p.Spec.AutomountServiceAccountToken == nil || *p.Spec.AutomountServiceAccountToken || p.Spec.ServiceAccountName != "" || p.Spec.RuntimeClassName != "gvisor" ||
		p.Spec.NodeSelector["disk"] != "ssd" || p.Spec.ImagePullSecrets[0]["name"] != "pull" || p.Spec.Tolerations[0]["key"] != "agents" ||
		c.ImagePullPolicy != "Never" || len(c.Env) != 0 || c.SecurityContext.AllowPrivilegeEscalation == nil || *c.SecurityContext.AllowPrivilegeEscalation {
		t.Errorf("manifest: %s", f.read("manifest"))
	}
	if got, _ := json.Marshal(c.Resources); string(got) != `{"limits":{"ephemeral-storage":"20Gi","memory":"2Gi"},"requests":{"cpu":"1","ephemeral-storage":"10Gi","memory":"1Gi"}}` {
		t.Errorf("resources: %s", got)
	}
	// The labels, which Kubernetes would refuse, are an annotation.
	if len(p.Metadata.Labels) != 1 || p.Metadata.Labels[labelOwner] != ownerLabel("me@here") || !strings.Contains(p.Metadata.Annotations[annotationLabels], "k8s@3") {
		t.Errorf("metadata: %+v", p.Metadata)
	}
	if slot.Address != config["namespace"].(string)+"/wi-one" {
		t.Errorf("address: %q", slot.Address)
	}
	if slot.Labels["wi.profile"] != "k8s@3" {
		t.Errorf("slot labels: %v", slot.Labels)
	}
	config["service_account"] = "agent"
	create(t, d, encode(t, config), "two")
	if m := f.read("manifest"); !strings.Contains(m, `"automountServiceAccountToken":true`) || !strings.Contains(m, `"serviceAccountName":"agent"`) {
		t.Errorf("with a service account: %s", m)
	}
}

// Every command names the slot's cluster and namespace, those of its handle
// whatever is current or configured later.
func TestTarget(t *testing.T) {
	f, d, config := newFake(t)
	delete(config, "context")
	delete(config, "namespace")
	slot := create(t, d, encode(t, config), "one")
	config["context"], config["namespace"] = "another", "elsewhere"
	raw := encode(t, config)
	if _, err := d.Status(t.Context(), raw, slot.Handle); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(t.Context(), raw, slot.Handle, slotprotocol.ExecRequest{Argv: []string{"true"}}, slotprotocol.Stdio{}); err != nil {
		t.Fatal(err)
	}
	if err := d.Destroy(t.Context(), raw, slot.Handle); err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(strings.TrimSpace(f.read("log")), "\n") {
		if !strings.Contains(line, `"config","view"`) && !strings.HasPrefix(line, `["--context=current","--namespace=theirs",`) {
			t.Errorf("a command without its target: %s", line)
		}
	}
}

func TestCreateAgain(t *testing.T) {
	f, d, config := newFake(t)
	raw := encode(t, config)
	first := create(t, d, raw, "one")
	if again := create(t, d, raw, "one"); string(again.Handle) != string(first.Handle) {
		t.Errorf("%s, then %s", first.Handle, again.Handle)
	}
	// Neither other settings nor another owner take the pod, nor remove it.
	for _, attempt := range []struct {
		image, owner, want string
	}{{"box:2", "me@here", "other settings"}, {"box:1", "you@there", "another owner"}} {
		config["image"] = attempt.image
		if _, err := d.Create(t.Context(), encode(t, config), slotprotocol.CreateRequest{SlotID: "one", Owner: attempt.owner}); err == nil || !strings.Contains(err.Error(), attempt.want) || len(f.pods()) != 1 {
			t.Errorf("%+v: %v, pods %v", attempt, err, f.pods())
		}
	}
	// One that ended is replaced.
	f.change(t, func(p object) { p["status"] = object{"phase": "Failed", "reason": "Evicted"} })
	if again := create(t, d, raw, "one"); string(again.Handle) == string(first.Handle) {
		t.Error("a create took over an evicted pod")
	}
}

// A create that fails says why in Kubernetes' words, and leaves no pod.
func TestCreateFailures(t *testing.T) {
	waiting := func(reason, message string) string {
		return `{"phase":"Pending","containerStatuses":[{"name":"slot","state":{"waiting":{"reason":"` + reason + `","message":"` + message + `"}}}]}`
	}
	for name, test := range map[string]struct{ file, text, want string }{
		"pull":          {"status", waiting("ErrImagePull", "pull access denied"), "ErrImagePull: pull access denied"},
		"never":         {"status", waiting("ErrImageNeverPull", "image is not present"), "image is not present"},
		"unschedulable": {"status", `{"phase":"Pending","conditions":[{"type":"PodScheduled","status":"False","reason":"Unschedulable","message":"0/3 nodes are available: 3 Insufficient cpu."}]}`, "Insufficient cpu"},
		"ended":         {"status", `{"phase":"Failed","containerStatuses":[{"name":"slot","state":{"terminated":{"reason":"StartError","message":"no such file: /bin/sh","exitCode":128}}}]}`, "no such file: /bin/sh"},
		"quota":         {"refuse", `Error from server (Forbidden): pods "wi-one" is forbidden: exceeded quota: small`, "exceeded quota: small"},
		"unreachable":   {"unreachable", "Unable to connect to the server: dial tcp: i/o timeout", "i/o timeout"},
		"unanswered":    {"unanswered", "Unable to connect to the server: EOF", "EOF"},
	} {
		t.Run(name, func(t *testing.T) {
			f, d, config := newFake(t)
			f.set(t, test.file, test.text)
			_, err := d.Create(t.Context(), encode(t, config), slotprotocol.CreateRequest{SlotID: "one", Owner: "o"})
			if err == nil || !strings.Contains(err.Error(), test.want) || strings.Contains(err.Error(), "memcache") {
				t.Errorf("%v", err)
			}
			if left := f.pods(); len(left) != 0 {
				t.Errorf("left %v", left)
			}
		})
	}
}

func TestCreateTimeout(t *testing.T) {
	f, d, config := newFake(t)
	d.waits.start = 300 * time.Millisecond
	f.set(t, "status", `{"phase":"Pending","containerStatuses":[{"name":"slot","state":{"waiting":{"reason":"ContainerCreating"}}}]}`)
	f.set(t, "events", `[{"reason":"FailedMount","message":"no such secret"}]`)
	_, err := d.Create(t.Context(), encode(t, config), slotprotocol.CreateRequest{SlotID: "one", Owner: "o"})
	if err == nil || !strings.Contains(err.Error(), "ContainerCreating; FailedMount: no such secret") || len(f.pods()) != 0 {
		t.Fatalf("%v, pods %v", err, f.pods())
	}
	ctx, cancel := context.WithCancel(t.Context())
	d.waits.start = time.Minute
	go func() {
		for len(f.pods()) == 0 {
			time.Sleep(5 * time.Millisecond)
		}
		cancel()
	}()
	if _, err = d.Create(ctx, encode(t, config), slotprotocol.CreateRequest{SlotID: "one", Owner: "o"}); err == nil || len(f.pods()) != 0 {
		t.Fatalf("cancelled: %v, pods %v", err, f.pods())
	}
}

func TestStatus(t *testing.T) {
	for name, test := range map[string]struct {
		edit func(object)
		want string
	}{
		"evicted": {func(p object) {
			p["status"] = object{"phase": "Failed", "reason": "Evicted", "message": "The node was low on resource: memory."}
		}, "low on resource"},
		"completed": {func(p object) { p["status"] = object{"phase": "Succeeded"} }, "has ended"},
		"killed": {func(p object) {
			p["status"] = object{"phase": "Running", "containerStatuses": []object{{"name": "slot", "state": object{"terminated": object{"reason": "OOMKilled", "exitCode": 137}}}}}
		}, "OOMKilled: its container ended with status 137"},
		"deleting": {func(p object) {
			p["metadata"].(object)["deletionTimestamp"] = "2026-01-02T03:04:05Z"
			p["status"].(object)["conditions"] = []object{{"type": "DisruptionTarget", "status": "True", "reason": "EvictionByEvictionAPI", "message": "drained"}}
		}, "EvictionByEvictionAPI: drained"},
		"replaced": {func(p object) { p["metadata"].(object)["uid"] = "another" }, "no longer exists"},
	} {
		t.Run(name, func(t *testing.T) {
			f, d, config := newFake(t)
			raw := encode(t, config)
			slot := create(t, d, raw, "one")
			if status, err := d.Status(t.Context(), raw, slot.Handle); err != nil || status.State != slotprotocol.StateRunning {
				t.Fatalf("running: %+v, %v", status, err)
			}
			// A cluster that cannot be reached says nothing of the pod.
			f.set(t, "unreachable", "Unable to connect to the server")
			if status, err := d.Status(t.Context(), raw, slot.Handle); err == nil || status.State != "" {
				t.Errorf("unreachable: %+v, %v", status, err)
			}
			if err := d.Destroy(t.Context(), raw, slot.Handle); err == nil {
				t.Error("destroyed in an unreachable cluster")
			}
			f.unset("unreachable")
			f.change(t, test.edit)
			if status, err := d.Status(t.Context(), raw, slot.Handle); err != nil || status.State != slotprotocol.StateMissing || !strings.Contains(status.Message, test.want) {
				t.Errorf("%+v, %v", status, err)
			}
			if err := d.Destroy(t.Context(), raw, slot.Handle); err != nil {
				t.Error(err)
			}
			if left := len(f.pods()); left != 0 && name != "replaced" || left != 1 && name == "replaced" {
				t.Errorf("%d pods left", left)
			}
		})
	}
}

func TestDestroy(t *testing.T) {
	f, d, config := newFake(t)
	raw := encode(t, config)
	slot := create(t, d, raw, "one")
	var annotations object
	f.change(t, func(p object) {
		meta := p["metadata"].(object)
		annotations, meta["annotations"] = meta["annotations"].(object), object{}
	})
	if err := d.Destroy(t.Context(), raw, slot.Handle); err == nil || len(f.pods()) != 1 {
		t.Fatalf("destroyed a pod without its marks: %v", err)
	}
	f.change(t, func(p object) { p["metadata"].(object)["annotations"] = annotations })
	f.set(t, "stuck", "1")
	d.waits.delete = 100 * time.Millisecond
	if err := d.Destroy(t.Context(), raw, slot.Handle); err == nil || !strings.Contains(err.Error(), "is not gone") {
		t.Fatalf("a pod that stays: %v", err)
	}
	f.unset("stuck")
	for range 2 {
		if err := d.Destroy(t.Context(), raw, slot.Handle); err != nil || len(f.pods()) != 0 {
			t.Fatalf("%v, pods %v", err, f.pods())
		}
	}
}

// What a process ends with is told from a client that failed, whatever the
// client's own status, and no value of its environment leaves by a command
// line or the manifest.
func TestExec(t *testing.T) {
	f, d, config := newFake(t)
	raw := encode(t, config)
	slot := create(t, d, raw, "one")
	var out, stderr bytes.Buffer
	run := func(script string) (int, error) {
		out.Reset()
		stderr.Reset()
		return d.Exec(t.Context(), raw, slot.Handle, slotprotocol.ExecRequest{Argv: []string{"sh", "-c", script}, Env: map[string]string{"TOKEN": "hush-hush"}}, slotprotocol.Stdio{Stdin: strings.NewReader("input"), Stdout: &out, Stderr: &stderr})
	}
	if code, err := run(`cat; printf %s "$TOKEN"; echo oops >&2; exit 1`); err != nil || code != 1 || out.String() != "inputhush-hush" || stderr.String() != "oops\n" {
		t.Errorf("%d, %v, %q, %q", code, err, out.String(), stderr.String())
	}
	f.set(t, "lost", "error: read tcp: connection reset by peer")
	if _, err := run("sleep 9"); err == nil || !strings.Contains(err.Error(), "connection reset") {
		t.Errorf("a lost connection: %v", err)
	}
	f.unset("lost")
	f.set(t, "unreachable", "Unable to connect to the server")
	if _, err := run("exit 0"); err == nil || !strings.Contains(err.Error(), "Unable to connect") {
		t.Errorf("unreachable: %v", err)
	}
	f.unset("unreachable")

	master, tty, err := pty.Open()
	if err != nil {
		t.Fatal(err)
	}
	defer master.Close()
	defer tty.Close()
	go func() { _, _ = io.Copy(io.Discard, master) }()
	if code, err := d.Exec(t.Context(), raw, slot.Handle, slotprotocol.ExecRequest{Argv: []string{"sh", "-c", `[ -t 0 ] && [ "$TOKEN" = hush-hush ] && exit 5`}, Env: map[string]string{"TOKEN": "hush-hush"}, TTY: true}, slotprotocol.Stdio{Stdin: tty, Stdout: tty, Stderr: tty}); err != nil || code != 5 {
		t.Errorf("terminal: %d, %v", code, err)
	}
	if strings.Contains(f.read("log")+f.read("manifest"), "hush") {
		t.Error("a value left on a command line or in the manifest")
	}
	_ = filepath.WalkDir(d.volume, func(path string, entry os.DirEntry, err error) error {
		if err == nil && entry.Type().IsRegular() {
			if data, _ := os.ReadFile(path); bytes.Contains(data, []byte("hush")) {
				t.Errorf("a value stays in %s", path)
			}
		}
		return nil
	})
}
