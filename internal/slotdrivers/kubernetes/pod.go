package kubernetes

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	slotprotocol "github.com/regb/workitem/slotdriver/protocol"
)

const (
	// container is the slot's container in its pod; an admission webhook
	// may add others.
	container = "slot"
	// volume is where the pod's scratch volume is mounted. It is root's
	// and writable by all, so the slot's user makes its own directories in
	// it. Short, since wi puts Unix sockets under the root.
	volume = "/wi"

	// labelOwner is a hash of the slot's owner, the only thing list selects
	// on. Kubernetes restricts what a label's value may hold, which wi's
	// labels do not follow (name@revision, -), so those are an annotation.
	labelOwner       = "wi/owner"
	annotationLabels = "wi/labels"
	// annotationConfig is a hash of the settings the pod was made with, so
	// that a retried create never adopts one made from others.
	annotationConfig = "wi/config"
)

func ownerLabel(owner string) string {
	sum := sha256.Sum256([]byte(owner))
	return hex.EncodeToString(sum[:16])
}

func configHash(config Config) string {
	config.Kubectl, config.Kubeconfig = "", ""
	encoded, _ := json.Marshal(config)
	sum := sha256.Sum256(encoded)
	return hex.EncodeToString(sum[:8])
}

func podName(slotID string) string { return "wi-" + slotID }

type object = map[string]any

// manifest is the pod of a slot. It holds no variable of any process: those
// come with each exec.
func manifest(config Config, name string, labels map[string]string) ([]byte, error) {
	encoded, err := json.Marshal(labels)
	if err != nil {
		return nil, err
	}
	slot := object{
		"name":  container,
		"image": config.Image,
		// The container only idles; wi runs everything with exec.
		"command":      []string{"/bin/sh", "-c", `trap 'exit 0' TERM INT; while :; do sleep 86400 & wait $!; done`},
		"volumeMounts": []object{{"name": "wi", "mountPath": volume}},
		"securityContext": object{
			"allowPrivilegeEscalation": false,
			"capabilities":             object{"drop": []string{"ALL"}},
		},
	}
	if policy := pullPolicies[config.Pull]; policy != "" {
		slot["imagePullPolicy"] = policy
	}
	resources := object{}
	for kind, amounts := range map[string][3]Quantity{"requests": {config.CPUs, config.Memory, config.Storage}, "limits": {config.CPUsLimit, config.MemoryLimit, config.StorageLimit}} {
		amount := object{}
		for i, resource := range []string{"cpu", "memory", "ephemeral-storage"} {
			if amounts[i] != "" {
				amount[resource] = string(amounts[i])
			}
		}
		if len(amount) > 0 {
			resources[kind] = amount
		}
	}
	if len(resources) > 0 {
		slot["resources"] = resources
	}
	spec := object{
		"restartPolicy":                "Never",
		"automountServiceAccountToken": config.ServiceAccount != "",
		// No variables naming the namespace's services; the API server's
		// are always there.
		"enableServiceLinks": false,
		// The pod's own process 1, not the idling shell, takes and reaps
		// the processes whose parents ended.
		"shareProcessNamespace":         true,
		"terminationGracePeriodSeconds": 5,
		"securityContext":               object{"seccompProfile": object{"type": "RuntimeDefault"}},
		"volumes":                       []object{{"name": "wi", "emptyDir": object{}}},
		"containers":                    []object{slot},
	}
	if config.ServiceAccount != "" {
		spec["serviceAccountName"] = config.ServiceAccount
	}
	if len(config.ImagePullSecrets) > 0 {
		var secrets []object
		for _, secret := range config.ImagePullSecrets {
			secrets = append(secrets, object{"name": secret})
		}
		spec["imagePullSecrets"] = secrets
	}
	if len(config.NodeSelector) > 0 {
		spec["nodeSelector"] = config.NodeSelector
	}
	if len(config.Tolerations) > 0 {
		spec["tolerations"] = config.Tolerations
	}
	if config.RuntimeClass != "" {
		spec["runtimeClassName"] = config.RuntimeClass
	}
	return json.Marshal(object{
		"apiVersion": "v1",
		"kind":       "Pod",
		"metadata": object{
			"name":        name,
			"labels":      object{labelOwner: ownerLabel(labels[slotprotocol.LabelOwner])},
			"annotations": object{annotationLabels: string(encoded), annotationConfig: configHash(config)},
		},
		"spec": spec,
	})
}

// pod is what the driver reads of one.
type pod struct {
	Metadata struct {
		Name              string            `json:"name"`
		UID               string            `json:"uid"`
		Annotations       map[string]string `json:"annotations"`
		DeletionTimestamp *time.Time        `json:"deletionTimestamp"`
	} `json:"metadata"`
	Spec struct {
		NodeName string `json:"nodeName"`
	} `json:"spec"`
	Status struct {
		Phase      string `json:"phase"`
		Reason     string `json:"reason"`
		Message    string `json:"message"`
		Conditions []struct {
			Type    string `json:"type"`
			Status  string `json:"status"`
			Reason  string `json:"reason"`
			Message string `json:"message"`
		} `json:"conditions"`
		ContainerStatuses []struct {
			Name  string `json:"name"`
			State struct {
				Running    *struct{} `json:"running"`
				Waiting    *reason   `json:"waiting"`
				Terminated *reason   `json:"terminated"`
			} `json:"state"`
		} `json:"containerStatuses"`
	} `json:"status"`
}

// reason is why Kubernetes says something is as it is.
type reason struct {
	Reason   string `json:"reason"`
	Message  string `json:"message"`
	ExitCode int    `json:"exitCode"`
}

func (r reason) String() string {
	switch {
	case r.Message == "":
		return r.Reason
	case r.Reason == "":
		return r.Message
	}
	return r.Reason + ": " + strings.TrimSpace(r.Message)
}

// labels are wi's labels of the pod's slot, or nil for a pod that is none.
func (p *pod) labels() map[string]string {
	var labels map[string]string
	if json.Unmarshal([]byte(p.Metadata.Annotations[annotationLabels]), &labels) != nil {
		return nil
	}
	return labels
}

// owned reports a pod that carries the marks of an owner's slot.
func (p *pod) owned(owner string) bool {
	labels := p.labels()
	return labels[slotprotocol.LabelOwner] == owner && podName(labels[slotprotocol.LabelSlot]) == p.Metadata.Name
}

// gone says why a pod runs nothing any more, and never will: it is being
// deleted, or its container ended.
func (p *pod) gone() (string, bool) {
	name := "pod " + p.Metadata.Name
	why := reason{Reason: p.Status.Reason, Message: p.Status.Message}
	var ended *reason
	for _, c := range p.Status.ContainerStatuses {
		if c.Name == container {
			ended = c.State.Terminated
		}
	}
	switch {
	case p.Status.Phase == "Failed" || p.Status.Phase == "Succeeded" || ended != nil:
		if why.String() == "" && ended != nil {
			why = *ended
			if why.Message == "" {
				why.Message = fmt.Sprintf("its container ended with status %d", ended.ExitCode)
			}
		}
		if why.String() == "" {
			return name + " has ended", true
		}
		return name + " has ended: " + why.String(), true
	case p.Metadata.DeletionTimestamp != nil:
		// An eviction says why before it deletes.
		for _, condition := range p.Status.Conditions {
			if condition.Type == "DisruptionTarget" && condition.Status == "True" {
				return name + " is being deleted: " + reason{Reason: condition.Reason, Message: condition.Message}.String(), true
			}
		}
		return name + " is being deleted", true
	}
	return "", false
}

func (p *pod) running() bool {
	for _, c := range p.Status.ContainerStatuses {
		if c.Name == container {
			return c.State.Running != nil && p.Metadata.DeletionTimestamp == nil && p.Status.Phase == "Running"
		}
	}
	return false
}

// waiting says what a pod that does not run yet waits for.
func (p *pod) waiting() (why reason, unschedulable bool) {
	for _, c := range p.Status.ContainerStatuses {
		if c.Name == container && c.State.Waiting != nil {
			return *c.State.Waiting, false
		}
	}
	for _, condition := range p.Status.Conditions {
		if condition.Type == "PodScheduled" && condition.Status == "False" {
			return reason{Reason: condition.Reason, Message: condition.Message}, condition.Reason == "Unschedulable"
		}
	}
	return reason{Reason: p.Status.Reason, Message: p.Status.Message}, false
}
