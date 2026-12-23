package kubernetes

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"time"

	"github.com/regb/workitem/internal/slotdrivers/posixslot"
)

const (
	// answerTimeout bounds one request to the cluster.
	answerTimeout = 20 * time.Second
	// clientTimeout bounds a client making one, and what it looks up first.
	clientTimeout = 40 * time.Second
	// scriptTimeout bounds one of the driver's own scripts in a pod.
	scriptTimeout = time.Minute
)

// target is a namespace of a cluster, as the client is told on each command:
// what is current in the user's kubeconfig never decides.
type target struct {
	Context   string `json:"context"`
	Namespace string `json:"namespace"`
}

// kubectl is the client for one target.
type kubectl struct {
	driver Driver
	config Config
	target target
}

// at is the client for a slot's own target.
func (d Driver) at(config Config, t target) kubectl {
	return kubectl{driver: d, config: config, target: t}
}

// connect is the client for the target the settings name. What they leave
// out is read from the kubeconfig.
func (d Driver) connect(ctx context.Context, config Config) (kubectl, error) {
	k := d.at(config, target{Context: config.Context, Namespace: config.Namespace})
	if k.target.Context != "" && k.target.Namespace != "" {
		return k, nil
	}
	args := []string{"config", "view", "--minify", "--output", "json"}
	if config.Context != "" {
		args = append(args, "--context="+config.Context)
	}
	out, err := k.bare(ctx, nil, args...)
	if err != nil {
		return k, fmt.Errorf("find the cluster in the kubeconfig: %w", err)
	}
	var view struct {
		Current  string `json:"current-context"`
		Contexts []struct {
			Name    string `json:"name"`
			Context struct {
				Namespace string `json:"namespace"`
			} `json:"context"`
		} `json:"contexts"`
	}
	if err := json.Unmarshal([]byte(out), &view); err != nil {
		return k, fmt.Errorf("find the cluster in the kubeconfig: %w", err)
	}
	if k.target.Context == "" {
		k.target.Context = view.Current
	}
	if k.target.Context == "" {
		return k, fmt.Errorf("the kubeconfig has no current context: set the profile's context")
	}
	if k.target.Namespace == "" {
		k.target.Namespace = "default"
		for _, c := range view.Contexts {
			if c.Name == k.target.Context && c.Context.Namespace != "" {
				k.target.Namespace = c.Context.Namespace
			}
		}
	}
	return k, nil
}

// command prepares the client with args. It is not of a context: a
// cancelled exec first stops its process in the slot, which killing the
// client does not do.
func (k kubectl) command(args ...string) (*exec.Cmd, error) {
	client := k.config.Kubectl
	if client == "" {
		client = "kubectl"
	}
	client, err := posixslot.Client(Name, client, k.driver.SearchPath)
	if err != nil {
		return nil, err
	}
	if k.config.Kubeconfig != "" {
		args = append([]string{"--kubeconfig=" + k.config.Kubeconfig}, args...)
	}
	cmd := exec.Command(client, args...)
	if k.driver.SearchPath != "" {
		// A kubeconfig may name a program that gets its credentials.
		cmd.Env = append(posixslot.WithoutPrefix(os.Environ(), "PATH="), "PATH="+k.driver.SearchPath)
	}
	return cmd, nil
}

func (k kubectl) targeted(args ...string) []string {
	return append([]string{"--context=" + k.target.Context, "--namespace=" + k.target.Namespace}, args...)
}

// call makes a request to the cluster and returns the client's output.
func (k kubectl) call(ctx context.Context, stdin []byte, args ...string) (string, error) {
	return k.bare(ctx, stdin, k.targeted(append([]string{"--request-timeout=" + answerTimeout.String()}, args...)...)...)
}

func (k kubectl) bare(ctx context.Context, stdin []byte, args ...string) (string, error) {
	cmd, err := k.command(args...)
	if err != nil {
		return "", err
	}
	bounded, cancel := context.WithTimeout(ctx, clientTimeout)
	defer cancel()
	if stdin != nil {
		cmd.Stdin = bytes.NewReader(stdin)
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	// A program the client started may keep its output open.
	cmd.WaitDelay = time.Second
	if err := bounded.Err(); err != nil {
		return "", err
	}
	if err := cmd.Start(); err != nil {
		return "", err
	}
	stop := context.AfterFunc(bounded, func() { _ = cmd.Process.Kill() })
	defer stop()
	err = cmd.Wait()
	switch {
	case ctx.Err() != nil:
		return "", ctx.Err()
	case bounded.Err() != nil:
		return "", &clientError{"the cluster did not answer in time"}
	case err != nil && !errors.Is(err, exec.ErrWaitDelay):
		detail := complaint(stderr.String())
		if detail == "" {
			detail = err.Error()
		}
		return "", &clientError{detail}
	}
	return stdout.String(), nil
}

// clientError is what the client said when it failed: that the cluster
// refused, or could not be reached.
type clientError struct{ detail string }

func (e *clientError) Error() string { return "kubectl: " + e.detail }

// logLine is a line of the client's log, which repeats a failure to connect
// several times before the client says it.
var logLine = regexp.MustCompile(`^[EWI][0-9]{4} `)

// complaint is what the client said without its log.
func complaint(stderr string) string {
	var said []string
	for _, line := range strings.Split(stderr, "\n") {
		if line = strings.TrimSpace(line); line != "" && !logLine.MatchString(line) {
			said = append(said, line)
		}
	}
	if len(said) == 0 {
		return strings.TrimSpace(stderr)
	}
	return strings.Join(said, "; ")
}

// pods lists the pods a selector names. That there is none is the cluster's
// answer, an empty list, never a failure mistaken for one: asking for a pod
// by name would take a proxy's "not found" for the pod's.
func (k kubectl) pods(ctx context.Context, selector string) ([]pod, error) {
	out, err := k.call(ctx, nil, "get", "pods", selector, "--output=json")
	if err != nil {
		return nil, err
	}
	var list struct {
		Kind  string `json:"kind"`
		Items []pod  `json:"items"`
	}
	if err := json.Unmarshal([]byte(out), &list); err != nil {
		return nil, fmt.Errorf("kubectl: read the list of pods: %w", err)
	}
	if list.Kind != "List" && list.Kind != "PodList" || list.Items == nil {
		return nil, fmt.Errorf("kubectl: expected a list of pods, not %q", list.Kind)
	}
	return list.Items, nil
}

// pod returns the pod of that name, or nil when there is none.
func (k kubectl) pod(ctx context.Context, name string) (*pod, error) {
	found, err := k.pods(ctx, "--field-selector=metadata.name="+name)
	if err != nil {
		return nil, err
	}
	for i := range found {
		if found[i].Metadata.Name == name {
			return &found[i], nil
		}
	}
	return nil, nil
}

// exec prepares the client running argv in the slot's container.
func (k kubectl) exec(name string, tty bool, argv []string) (*exec.Cmd, error) {
	args := []string{"exec", "--stdin", "--quiet", "--container=" + container}
	if tty {
		args = append(args, "--tty")
	}
	return k.command(k.targeted(append(append(args, name, "--"), argv...)...)...)
}

// script runs one of the driver's own scripts in the slot, and returns what
// it printed.
func (k kubectl) script(ctx context.Context, name string, stdin io.Reader, script string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, scriptTimeout)
	defer cancel()
	confirmation := posixslot.NewConfirmation(rand.Text(), nil)
	line := posixslot.OneLine("PATH=" + posixslot.SystemPath + "; export PATH\nset -- " + posixslot.QuoteAll(args) + "\n(\n" + script + "\n)\nwi_s=$?\n" + confirmation.Report())
	cmd, err := k.exec(name, false, posixslot.LineReader)
	if err != nil {
		return "", err
	}
	input := io.Reader(strings.NewReader(line))
	if stdin != nil {
		input = io.MultiReader(input, stdin)
	}
	var stdout bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, confirmation
	cmd.WaitDelay = time.Second
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if err := posixslot.Start(cmd, input); err != nil {
		return "", err
	}
	stop := context.AfterFunc(ctx, func() { _ = cmd.Process.Kill() })
	defer stop()
	_ = cmd.Wait()
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	status, ok := confirmation.Status()
	switch detail := complaint(confirmation.Said()); {
	case !ok:
		return "", execFailure(detail)
	case status != 0 && detail == "":
		return "", fmt.Errorf("a script of wi's in the slot ended with status %d", status)
	case status != 0:
		return "", fmt.Errorf("in the slot: %s", detail)
	}
	return stdout.String(), nil
}

// execFailure is an exec that ended without its process's status.
func execFailure(detail string) error {
	if detail == "" {
		detail = "the connection to the pod was lost"
	}
	return &clientError{detail}
}
