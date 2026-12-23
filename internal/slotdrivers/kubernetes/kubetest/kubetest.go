// Package kubetest gives tests a Kubernetes cluster of their own: k3s in a
// local Docker container, behind a TCP bridge the test can break. Nothing
// of it reads the caller's kubeconfig or reaches a cluster it names.
package kubetest

import (
	"bytes"
	"context"
	"crypto/rand"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/regb/workitem/internal/slotdrivers/ssh/sshtest"
)

const (
	// name is what sshtest.LiveVariable calls the driver.
	name = "kubernetes"
	// k3s is the cluster's image.
	k3s = "rancher/k3s:v1.37.4-k3s1"
	// Image is the slots' image in the cluster: what a slot needs, with a
	// user of its own, box.
	Image = "wi-kubetest:latest"
	// RootImage is the same, run as root.
	RootImage = "wi-sshtest:latest"
	// Context is the cluster's in the kubeconfig.
	Context = "kubetest"
)

//go:embed start.sh
var startScript string

// Cluster is a cluster reached through a bridge of the test's own.
type Cluster struct {
	*sshtest.Bridge
	// Kubeconfig names only this cluster, through the bridge.
	Kubeconfig string
	kubectl    string
}

// node is the container one test process's tests share: starting a cluster
// takes longer than most of them.
var node struct {
	once       sync.Once
	container  string
	address    string
	kubeconfig string
	err        error
}

// Start gives the test the cluster, or skips it unless the driver's
// Docker-backed tests were asked for. Main removes it.
func Start(t testing.TB) *Cluster {
	t.Helper()
	sshtest.RequireDocker(t, name)
	kubectl, err := exec.LookPath("kubectl")
	if err != nil {
		t.Skip("kubectl is not installed")
	}
	image := sshtest.Image(t, name)
	node.once.Do(func() { node.err = run(image) })
	if node.err != nil {
		t.Fatal(node.err)
	}
	c := &Cluster{Kubeconfig: filepath.Join(t.TempDir(), "kubeconfig"), kubectl: kubectl}
	if c.Bridge, err = sshtest.NewBridge(node.address); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	server := regexp.MustCompile(`server: \S+`).ReplaceAllString(node.kubeconfig, fmt.Sprintf("server: https://127.0.0.1:%d", c.Port()))
	server = regexp.MustCompile(`(?m)(name|cluster|user|current-context): default$`).ReplaceAllString(server, "$1: "+Context)
	if err := os.WriteFile(c.Kubeconfig, []byte(server), 0o600); err != nil {
		t.Fatal(err)
	}
	return c
}

// Main runs the tests of a TestMain, and removes the cluster they started.
func Main(tests func() int) int {
	defer func() {
		if node.container == "" {
			return
		}
		if _, err := docker(nil, "rm", "--force", "--volumes", node.container); err != nil {
			fmt.Fprintf(os.Stderr, "remove the test's cluster: %v\n", err)
		}
	}()
	return tests()
}

// run starts the node and waits until it takes pods.
func run(base string) error {
	image, err := slotImage(base)
	if err != nil {
		return err
	}
	node.container = "wi-kubetest-" + strings.ToLower(rand.Text()[:10])
	if _, err := docker(nil, "run", "--detach", "--privileged", "--name", node.container, "--label", "wi.kubetest=1", "--tmpfs", "/run", "--tmpfs", "/var/run", "--publish", "127.0.0.1::6443", "--entrypoint", "/bin/sh", k3s, "-c", startScript); err != nil {
		return err
	}
	if node.address, err = docker(nil, "port", node.container, "6443/tcp"); err != nil {
		return err
	}
	node.address, _, _ = strings.Cut(node.address, "\n")
	inside := func(args ...string) (string, error) {
		return docker(nil, append([]string{"exec", node.container}, args...)...)
	}
	// The default service account is the last thing a pod needs.
	err = until(90*time.Second, func() error {
		if state, err := docker(nil, "inspect", "--format", "{{.State.Running}}", node.container); err != nil || state != "true" {
			return errEnded
		}
		if _, err := inside("kubectl", "get", "serviceaccount", "default"); err != nil {
			return err
		}
		out, err := inside("kubectl", "wait", "--for=condition=Ready", "node", "--all", "--timeout=5s")
		if err == nil && !strings.Contains(out, "condition met") {
			err = errors.New(out)
		}
		return err
	})
	if err != nil {
		logs, _ := docker(nil, "logs", "--tail", "20", node.container)
		return fmt.Errorf("the cluster did not start: %w\n%s", err, logs)
	}
	if node.kubeconfig, err = inside("cat", "/etc/rancher/k3s/k3s.yaml"); err != nil {
		return err
	}
	// Into the node's own store: no registry has it.
	save := sshtest.DockerCommand(context.Background(), "save", image, base)
	archive, err := save.StdoutPipe()
	if err != nil {
		return err
	}
	if err := save.Start(); err != nil {
		return err
	}
	_, err = docker(archive, "exec", "--interactive", node.container, "ctr", "--namespace", "k8s.io", "images", "import", "-")
	return errors.Join(err, save.Wait())
}

// slotImage builds the slots' image on the harness's of the ssh driver. Test
// processes run side by side, and Docker fails one of two builds of the
// same image at once.
func slotImage(base string) (string, error) {
	lock, err := os.OpenFile(filepath.Join(os.TempDir(), "wi-kubetest-build.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return "", err
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		return "", err
	}
	_, err = docker(strings.NewReader("FROM "+base+"\nUSER box\n"), "build", "--quiet", "--tag", Image, "-")
	return Image, err
}

var errEnded = errors.New("its container ended")

func until(limit time.Duration, try func() error) error {
	for deadline := time.Now().Add(limit); ; time.Sleep(250 * time.Millisecond) {
		err := try()
		if err == nil || errors.Is(err, errEnded) || time.Now().After(deadline) {
			return err
		}
	}
}

func docker(stdin interface{ Read([]byte) (int, error) }, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	cmd := sshtest.DockerCommand(ctx, args...)
	if stdin != nil {
		cmd.Stdin = stdin
	}
	return output(cmd)
}

func output(cmd *exec.Cmd) (string, error) {
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("%s: %w: %s", strings.Join(cmd.Args[:2], " "), err, bytes.TrimSpace(stderr.Bytes()))
	}
	return strings.TrimSpace(stdout.String()), nil
}

// Namespace makes a namespace of the test's own.
func (c *Cluster) Namespace(t testing.TB) string {
	t.Helper()
	namespace := "t-" + strings.ToLower(rand.Text()[:10])
	c.Kubectl(t, "create", "namespace", namespace)
	return namespace
}

// Config is the kubernetes driver's settings for a namespace of the cluster.
func (c *Cluster) Config(namespace string) map[string]any {
	return map[string]any{"image": Image, "pull": "never", "kubeconfig": c.Kubeconfig, "context": Context, "namespace": namespace, "kubectl": c.kubectl}
}

// JSON is Config encoded.
func (c *Cluster) JSON(namespace string) json.RawMessage {
	data, _ := json.Marshal(c.Config(namespace))
	return data
}

// Kubectl runs a command in the cluster, not through the bridge, and
// returns what it printed.
func (c *Cluster) Kubectl(t testing.TB, args ...string) string {
	t.Helper()
	out, err := docker(nil, append([]string{"exec", node.container, "kubectl"}, args...)...)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// Token makes the kubeconfig's user the one of a service account's token,
// instead of the cluster's admin.
func (c *Cluster) Token(t testing.TB, token string) {
	t.Helper()
	data, err := os.ReadFile(c.Kubeconfig)
	if err != nil {
		t.Fatal(err)
	}
	text := regexp.MustCompile(`(?m)^    client-key-data: .*$`).ReplaceAllString(string(data), "    token: "+token)
	text = regexp.MustCompile(`(?m)^    client-certificate-data: .*\n`).ReplaceAllString(text, "")
	if text == string(data) {
		t.Fatal("the kubeconfig has no client certificate to replace")
	}
	if err := os.WriteFile(c.Kubeconfig, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

// Evict evicts a pod, as draining its node does.
func (c *Cluster) Evict(t testing.TB, namespace, pod string) {
	t.Helper()
	eviction, _ := json.Marshal(map[string]any{"apiVersion": "policy/v1", "kind": "Eviction", "metadata": map[string]string{"name": pod, "namespace": namespace}})
	if _, err := docker(bytes.NewReader(eviction), "exec", "--interactive", node.container, "kubectl", "create", "--raw", "/api/v1/namespaces/"+namespace+"/pods/"+pod+"/eviction", "--filename=-"); err != nil {
		t.Fatal(err)
	}
}

// Pods are the names of a namespace's pods.
func (c *Cluster) Pods(t testing.TB, namespace string) []string {
	t.Helper()
	return strings.Fields(c.Kubectl(t, "--namespace", namespace, "get", "pods", "--output=jsonpath={.items[*].metadata.name}"))
}
