// Package kubernetes holds the built-in slot driver whose slots are pods of
// a Kubernetes cluster, reached with kubectl.
//
// Each slot is one pod, whose container idles until wi runs processes in it
// with kubectl exec. It lasts for one claim: a pod cannot be stopped and
// started again, and the cluster may end it at any time, with what it holds.
// Its sockets are not the host's, so wi reaches the agents in it through a
// slot agent (the relayed transport), and its checkout is a clone.
//
// kubectl exec has no option for variables, and shows its arguments to the
// host's other users: a process's script and variables go ahead on its
// stdin (see posixslot.Exec). Its exit status does not tell a process's
// from a failure of its own, so the slot reports it.
package kubernetes

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os/exec"
	"slices"
	"strings"
	"time"

	"github.com/regb/workitem/slotdriver/posixslot"
	slotprotocol "github.com/regb/workitem/slotdriver/protocol"
)

// Name is the driver's name.
const Name = "kubernetes"

// Version changes when the driver's behaviour does.
const Version = "1"

// waits bound how long a pod may take.
type waits struct {
	// start is for a pod to run, its image pulled.
	start time.Duration
	// schedule is for a node to take it: a cluster may have to add one.
	schedule time.Duration
	// retry is for the cluster to succeed in what it failed, such as
	// pulling the image, by a later try.
	retry time.Duration
	// silence is for a cluster that stops answering meanwhile.
	silence time.Duration
	// delete is for a deleted pod to be gone.
	delete time.Duration
	// poll is the time between two looks.
	poll time.Duration
}

var defaultWaits = waits{start: 10 * time.Minute, schedule: 3 * time.Minute, retry: 20 * time.Second, silence: 30 * time.Second, delete: 90 * time.Second, poll: 500 * time.Millisecond}

// Driver is the kubernetes slot driver.
type Driver struct {
	// SearchPath is where the client is looked for; empty means this
	// process's PATH.
	SearchPath string
	// waits replace the default ones, and volume the pod's, for tests.
	waits  *waits
	volume string
}

var _ slotprotocol.Driver = Driver{}

func (d Driver) wait() waits {
	if d.waits != nil {
		return *d.waits
	}
	return defaultWaits
}

// root is the directory wi owns in a slot.
func (d Driver) root() string { return d.scratch() + "/w" }

// records holds the records of a slot's execs.
func (d Driver) records() string { return d.scratch() + "/exec" }

func (d Driver) scratch() string {
	if d.volume != "" {
		return d.volume
	}
	return volume
}

func (d Driver) Describe() slotprotocol.Description {
	return slotprotocol.Description{Name: Name, Version: Version, Settings: settings, Capabilities: slotprotocol.Capabilities{Isolation: "container", TTY: true}}
}

func (d Driver) ValidateConfig(_ context.Context, raw json.RawMessage) error {
	_, err := parseConfig(raw)
	return err
}

// handle is a slot's pod: which one, not only its name, and whose.
type handle struct {
	target
	Pod   string `json:"pod"`
	UID   string `json:"uid"`
	Owner string `json:"owner"`
}

// parse reads the settings and a handle, and returns the client for the
// handle's own target.
func (d Driver) parse(raw, rawHandle json.RawMessage) (kubectl, handle, error) {
	config, err := parseConfig(raw)
	if err != nil {
		return kubectl{}, handle{}, err
	}
	var h handle
	if err := json.Unmarshal(rawHandle, &h); err != nil || h.Context == "" || !namespacePattern.MatchString(h.Namespace) || !namePattern.MatchString(h.Pod) || h.UID == "" || h.Owner == "" {
		return kubectl{}, handle{}, fmt.Errorf("invalid kubernetes slot handle")
	}
	return d.at(config, h.target), h, nil
}

func (k kubectl) slot(p *pod, owner string) slotprotocol.Slot {
	encoded, _ := json.Marshal(handle{target: k.target, Pod: p.Metadata.Name, UID: p.Metadata.UID, Owner: owner})
	labels := p.labels()
	return slotprotocol.Slot{Handle: encoded, SlotID: labels[slotprotocol.LabelSlot], Root: k.driver.root(), Address: k.target.Namespace + "/" + p.Metadata.Name, Labels: labels}
}

func (d Driver) Create(ctx context.Context, raw json.RawMessage, request slotprotocol.CreateRequest) (slotprotocol.Slot, error) {
	if err := (slotprotocol.Request{ProtocolVersion: slotprotocol.Version, Operation: slotprotocol.OperationCreate, Create: &request}).Validate(); err != nil {
		return slotprotocol.Slot{}, err
	}
	config, err := parseConfig(raw)
	if err != nil {
		return slotprotocol.Slot{}, err
	}
	if len(request.Mounts) > 0 {
		return slotprotocol.Slot{}, fmt.Errorf("kubernetes slots hold a clone and mount no host paths")
	}
	k, err := d.connect(ctx, config)
	if err != nil {
		return slotprotocol.Slot{}, err
	}
	slot, err := k.create(ctx, request)
	if err != nil {
		return slotprotocol.Slot{}, fmt.Errorf("create slot %s: %w", request.SlotID, err)
	}
	return slot, nil
}

func (k kubectl) create(ctx context.Context, request slotprotocol.CreateRequest) (_ slotprotocol.Slot, err error) {
	name := podName(request.SlotID)
	p, wasRunning, err := k.ensurePod(ctx, name, request)
	// A create that does not end well leaves no pod behind, nor one that the
	// cluster made without its answer arriving. A slot that ran before is
	// not this create's to remove.
	defer func() {
		var foreign *foreignError
		if err == nil || wasRunning || errors.As(err, &foreign) {
			return
		}
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), clientTimeout)
		defer cancel()
		if cleanupErr := k.clear(cleanup, name, request.Owner); cleanupErr != nil {
			err = fmt.Errorf("%w; its pod %s may remain: %v", err, name, cleanupErr)
		}
	}()
	if err != nil {
		return slotprotocol.Slot{}, err
	}
	if p, err = k.waitRunning(ctx, name, p.Metadata.UID); err != nil {
		return slotprotocol.Slot{}, err
	}
	gitName, gitEmail := posixslot.HostGitIdentity(ctx)
	out, err := k.script(ctx, name, nil, `set -e
umask 077
mkdir -p "$1" "$2"
(
  set +e
  set -- "$3" "$4"
`+posixslot.GitIdentityScript+`
) || { echo "cannot set the slot user's Git identity" >&2; exit 1; }
uname -s -m`, k.driver.root(), k.driver.records(), gitName, gitEmail)
	if err != nil {
		return slotprotocol.Slot{}, fmt.Errorf("prepare the slot: %w", err)
	}
	slot := k.slot(p, request.Owner)
	if slot.Platform, err = posixslot.ParsePlatform(out); err != nil {
		return slotprotocol.Slot{}, err
	}
	return slot, nil
}

// foreignError is a pod with the slot's name that is not the slot as asked.
type foreignError struct{ text string }

func (e *foreignError) Error() string { return e.text }

// ensurePod makes the slot's pod, or finds the one an earlier create made
// and reports whether it was running. One that ended is replaced: a slot
// being created holds nothing yet.
func (k kubectl) ensurePod(ctx context.Context, name string, request slotprotocol.CreateRequest) (*pod, bool, error) {
	labels := map[string]string{}
	for key, value := range request.Labels {
		if key != slotprotocol.LabelItem && key != slotprotocol.LabelGeneration {
			labels[key] = value
		}
	}
	labels[slotprotocol.LabelOwner], labels[slotprotocol.LabelSlot] = request.Owner, request.SlotID
	body, err := manifest(k.config, name, labels)
	if err != nil {
		return nil, false, err
	}
	for range 3 {
		if err := ctx.Err(); err != nil {
			return nil, false, err
		}
		// Not cancelled halfway: the cluster might make the pod after it
		// was looked for to be removed.
		_, createErr := k.call(context.WithoutCancel(ctx), body, "create", "--filename=-", "--output=name")
		found, err := k.pod(ctx, name)
		switch {
		case createErr != nil && !strings.Contains(createErr.Error(), "(AlreadyExists)"):
			return nil, false, createErr
		case err != nil:
			return nil, false, err
		case found == nil:
			continue
		case !found.owned(request.Owner):
			return nil, false, &foreignError{fmt.Sprintf("pod %s exists and belongs to another owner", name)}
		case createErr == nil:
			return found, false, nil
		}
		if _, gone := found.gone(); gone {
			if err := k.remove(ctx, found); err != nil {
				return nil, false, err
			}
			continue
		}
		if found.Metadata.Annotations[annotationConfig] != configHash(k.config) {
			return nil, false, &foreignError{fmt.Sprintf("pod %s was made from other settings; destroy the slot first", name)}
		}
		return found, found.running(), nil
	}
	return nil, false, fmt.Errorf("pod %s is deleted as soon as it is made", name)
}

// hopeless are the reasons for which a container never starts however long
// one waits, retried those the cluster tries again.
var (
	hopeless = []string{"InvalidImageName", "ErrImageNeverPull", "CreateContainerConfigError"}
	retried  = []string{"ErrImagePull", "ImagePullBackOff", "CreateContainerError"}
)

// waitRunning waits until the pod runs. One that does not in time, or
// cannot, fails with what Kubernetes says of it.
func (k kubectl) waitRunning(ctx context.Context, name, uid string) (*pod, error) {
	limits, began := k.driver.wait(), time.Now()
	answered, failing, unscheduled := began, time.Time{}, time.Time{}
	failure := ""
	for {
		p, err := k.pod(ctx, name)
		now := time.Now()
		var why reason
		switch {
		case ctx.Err() != nil:
			return nil, ctx.Err()
		case err != nil:
			if now.Sub(answered) > limits.silence {
				return nil, fmt.Errorf("wait for pod %s: %w", name, err)
			}
			why.Message = err.Error()
		case p == nil || p.Metadata.UID != uid:
			return nil, fmt.Errorf("pod %s was deleted while it started", name)
		default:
			answered = now
			if p.running() {
				return p, nil
			}
			if ended, gone := p.gone(); gone {
				return nil, errors.New(ended)
			}
			unschedulable := false
			why, unschedulable = p.waiting()
			switch {
			case slices.Contains(hopeless, why.Reason):
				return nil, fmt.Errorf("pod %s cannot start: %s", name, why)
			case slices.Contains(retried, why.Reason):
				// While it waits to try again, the cluster may no longer say
				// what the registry answered.
				if failure == "" || why.Reason != "ImagePullBackOff" {
					failure = why.String()
				}
				if failing.IsZero() {
					failing = now
				}
				if now.Sub(failing) >= limits.retry {
					return nil, fmt.Errorf("pod %s cannot start: %s", name, failure)
				}
			}
			if !unschedulable {
				unscheduled = time.Time{}
			} else if unscheduled.IsZero() {
				unscheduled = now
			} else if now.Sub(unscheduled) >= limits.schedule {
				return nil, fmt.Errorf("no node took pod %s within %s: %s", name, limits.schedule, why)
			}
		}
		if now.Sub(began) >= limits.start {
			detail := why.String()
			if event := k.lastWarning(ctx, uid); event != "" {
				detail = strings.TrimPrefix(detail+"; "+event, "; ")
			}
			if detail == "" {
				detail = "Kubernetes gives no reason"
			}
			return nil, fmt.Errorf("pod %s did not start within %s: %s", name, limits.start, detail)
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(limits.poll):
		}
	}
}

// lastWarning is the latest warning among a pod's events, which say what its
// status does not, such as a volume that cannot be mounted. The user may not
// be allowed to read them.
func (k kubectl) lastWarning(ctx context.Context, uid string) string {
	out, err := k.call(ctx, nil, "get", "events", "--field-selector=involvedObject.uid="+uid+",type=Warning", "--sort-by=.metadata.creationTimestamp", "--output=json")
	if err != nil {
		return ""
	}
	var list struct {
		Items []reason `json:"items"`
	}
	if json.Unmarshal([]byte(out), &list) != nil || len(list.Items) == 0 {
		return ""
	}
	return list.Items[len(list.Items)-1].String()
}

// clear removes the pod of that name if it is the owner's.
func (k kubectl) clear(ctx context.Context, name, owner string) error {
	p, err := k.pod(ctx, name)
	if err != nil || p == nil || !p.owned(owner) {
		return err
	}
	return k.remove(ctx, p)
}

// remove deletes this pod, never another that took its name, and waits
// until it is gone.
func (k kubectl) remove(ctx context.Context, p *pod) error {
	name, uid := p.Metadata.Name, p.Metadata.UID
	limits := k.driver.wait()
	options, _ := json.Marshal(object{"kind": "DeleteOptions", "apiVersion": "v1", "preconditions": object{"uid": uid}})
	uri := "/api/v1/namespaces/" + url.PathEscape(k.target.Namespace) + "/pods/" + url.PathEscape(name)
	_, deleteErr := k.call(ctx, options, "delete", "--raw="+uri, "--filename=-")
	for deadline := time.Now().Add(limits.delete); ; {
		// Whatever the delete said, what counts is that the pod is gone.
		left, err := k.pod(ctx, name)
		switch {
		case err == nil && (left == nil || left.Metadata.UID != uid):
			return nil
		case deleteErr != nil:
			return deleteErr
		case ctx.Err() != nil:
			return ctx.Err()
		case time.Now().After(deadline):
			if err != nil {
				return err
			}
			return fmt.Errorf("pod %s was deleted, but is not gone after %s: its node %s may be out of the cluster's reach", name, limits.delete, left.Spec.NodeName)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(limits.poll):
		}
	}
}

func (d Driver) Status(ctx context.Context, raw, rawHandle json.RawMessage) (slotprotocol.Status, error) {
	k, h, err := d.parse(raw, rawHandle)
	if err != nil {
		return slotprotocol.Status{}, err
	}
	p, err := k.pod(ctx, h.Pod)
	if err != nil {
		return slotprotocol.Status{}, err
	}
	status := slotprotocol.Status{State: slotprotocol.StateMissing, Address: h.Namespace + "/" + h.Pod}
	if p == nil || p.Metadata.UID != h.UID {
		status.Message = "pod " + h.Pod + " no longer exists"
		return status, nil
	}
	if why, gone := p.gone(); gone {
		status.Message = why
		return status, nil
	}
	if !p.running() {
		// It ran once: the cluster does not know what became of it.
		return slotprotocol.Status{}, fmt.Errorf("the state of pod %s is not known: phase %s", h.Pod, p.Status.Phase)
	}
	status.State = slotprotocol.StateRunning
	return status, nil
}

var errNoStop = errors.New("a kubernetes slot cannot be stopped and started: it lasts until it is destroyed")

func (d Driver) Start(context.Context, json.RawMessage, json.RawMessage) error { return errNoStop }
func (d Driver) Stop(context.Context, json.RawMessage, json.RawMessage) error  { return errNoStop }

func (d Driver) Destroy(ctx context.Context, raw, rawHandle json.RawMessage) error {
	k, h, err := d.parse(raw, rawHandle)
	if err != nil {
		return err
	}
	p, err := k.pod(ctx, h.Pod)
	if err != nil {
		return err
	}
	if p == nil || p.Metadata.UID != h.UID {
		return nil
	}
	if !p.owned(h.Owner) {
		return fmt.Errorf("pod %s does not carry the marks of this installation's slot: not deleted", h.Pod)
	}
	return k.remove(ctx, p)
}

func (d Driver) List(ctx context.Context, raw json.RawMessage, owner string) ([]slotprotocol.Slot, error) {
	if strings.TrimSpace(owner) == "" {
		return nil, fmt.Errorf("list requires an owner")
	}
	config, err := parseConfig(raw)
	if err != nil {
		return nil, err
	}
	k, err := d.connect(ctx, config)
	if err != nil {
		return nil, err
	}
	found, err := k.pods(ctx, "--selector="+labelOwner+"="+ownerLabel(owner))
	if err != nil {
		return nil, err
	}
	slots := []slotprotocol.Slot{}
	for i := range found {
		if found[i].owned(owner) {
			slots = append(slots, k.slot(&found[i], owner))
		}
	}
	return slots, nil
}

func (d Driver) Exec(ctx context.Context, raw, rawHandle json.RawMessage, request slotprotocol.ExecRequest, stdio slotprotocol.Stdio) (int, error) {
	if err := (slotprotocol.Request{ProtocolVersion: slotprotocol.Version, Operation: slotprotocol.OperationExec, Handle: rawHandle, Exec: &request}).Validate(); err != nil {
		return 0, err
	}
	k, h, err := d.parse(raw, rawHandle)
	if err != nil {
		return 0, err
	}
	return k.process(h.Pod, request, stdio).Run(ctx)
}

func (k kubectl) process(name string, request slotprotocol.ExecRequest, stdio slotprotocol.Stdio) posixslot.Exec {
	dir := request.Dir
	if dir == "" {
		dir = k.driver.root()
	}
	return posixslot.Exec{
		Request: request, Stdio: stdio, Records: k.driver.records(), Dir: dir,
		Client: func(_ context.Context, argv []string) (*exec.Cmd, func(), error) {
			cmd, err := k.exec(name, request.TTY, argv)
			return cmd, func() {}, err
		},
		Script: func(ctx context.Context, stdin io.Reader, script string, args ...string) (string, error) {
			return k.script(ctx, name, stdin, script, args...)
		},
		Confirmed: true,
		Failure:   func(_ int, stderr string) error { return execFailure(complaint(stderr)) },
		// The connection may be what broke.
		ClientGrace: time.Second,
	}
}
