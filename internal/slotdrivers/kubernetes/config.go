package kubernetes

import (
	"bytes"
	"encoding/json"
	"fmt"
	"path"
	"regexp"
	"strings"

	slotprotocol "github.com/regb/workitem/slotdriver/protocol"
)

// Config is a placement profile's settings for this driver.
type Config struct {
	// Image is the slot's container image. It provides sh, git and the
	// agent CLIs the item's agent profiles use, and tmux for terminal
	// agents. Its user runs the slot's processes.
	Image string `json:"image"`
	// Kubeconfig is the client's configuration file; empty means the
	// daemon's user's.
	Kubeconfig string `json:"kubeconfig,omitempty"`
	// Context is the cluster and user, a context of the kubeconfig; empty
	// means the one current when a slot is created, which the slot keeps.
	Context string `json:"context,omitempty"`
	// Namespace holds the pods; empty means the context's.
	Namespace string `json:"namespace,omitempty"`
	// ServiceAccount is the pods' identity in the cluster, whose token they
	// then get. Without one they get none.
	ServiceAccount string `json:"service_account,omitempty"`
	// ImagePullSecrets are secrets of the namespace.
	ImagePullSecrets []string `json:"image_pull_secrets,omitempty"`
	// Pull is when the image is pulled: missing, always or never. Empty
	// means Kubernetes' choice, always for the tag latest.
	Pull         string            `json:"pull,omitempty"`
	NodeSelector map[string]string `json:"node_selector,omitempty"`
	Tolerations  []Toleration      `json:"tolerations,omitempty"`
	// CPUs, Memory and Storage are what a slot requests, the limits what it
	// may use. Storage is the node's disk, where the checkout is.
	CPUs         Quantity `json:"cpus,omitempty"`
	Memory       Quantity `json:"memory,omitempty"`
	Storage      Quantity `json:"storage,omitempty"`
	CPUsLimit    Quantity `json:"cpus_limit,omitempty"`
	MemoryLimit  Quantity `json:"memory_limit,omitempty"`
	StorageLimit Quantity `json:"storage_limit,omitempty"`
	// RuntimeClass selects the pods' container runtime.
	RuntimeClass string `json:"runtime_class,omitempty"`
	// Kubectl is the client; empty means kubectl on PATH.
	Kubectl string `json:"kubectl,omitempty"`
}

// settings describes Config to the people who write profiles.
var settings = []slotprotocol.Setting{
	{Name: "image", Type: slotprotocol.TypeString, Description: "The slot's image, with sh, git and the agents' CLIs", Required: true},
	{Name: "kubeconfig", Type: slotprotocol.TypeString, Description: "The client's configuration file"},
	{Name: "context", Type: slotprotocol.TypeString, Description: "The context of the kubeconfig: the cluster and user"},
	{Name: "namespace", Type: slotprotocol.TypeString, Description: "The pods' namespace (default the context's)"},
	{Name: "service_account", Type: slotprotocol.TypeString, Description: "The pods' identity in the cluster, whose token they get"},
	{Name: "image_pull_secrets", Type: slotprotocol.TypeList, Description: "Secrets of the namespace to pull the image with"},
	{Name: "pull", Type: slotprotocol.TypeString, Description: "When the image is pulled", Values: []string{"missing", "always", "never"}},
	{Name: "node_selector", Type: slotprotocol.TypeMap, Description: "Labels of the nodes to run on"},
	{Name: "tolerations", Type: slotprotocol.TypeList, Description: "Tolerations, with the names Kubernetes gives their fields"},
	{Name: "cpus", Type: slotprotocol.TypeString, Description: "The CPUs a slot requests, such as 500m or 2"},
	{Name: "memory", Type: slotprotocol.TypeString, Description: "The memory a slot requests, such as 2Gi"},
	{Name: "storage", Type: slotprotocol.TypeString, Description: "The node's disk a slot requests"},
	{Name: "cpus_limit", Type: slotprotocol.TypeString, Description: "The most CPUs a slot may use"},
	{Name: "memory_limit", Type: slotprotocol.TypeString, Description: "The most memory a slot may use"},
	{Name: "storage_limit", Type: slotprotocol.TypeString, Description: "The most disk a slot may use"},
	{Name: "runtime_class", Type: slotprotocol.TypeString, Description: "The pods' container runtime"},
	{Name: "kubectl", Type: slotprotocol.TypeString, Description: "The client (default kubectl on PATH)"},
}

// Toleration is a pod's toleration, with Kubernetes' names.
type Toleration struct {
	Key      string `json:"key,omitempty"`
	Operator string `json:"operator,omitempty"`
	Value    string `json:"value,omitempty"`
	Effect   string `json:"effect,omitempty"`
}

// Quantity is an amount of a resource, such as 500m or 2Gi. A plain number
// may be given as one.
type Quantity string

func (q *Quantity) UnmarshalJSON(data []byte) error {
	var number json.Number
	if json.Unmarshal(data, &number) == nil {
		*q = Quantity(number)
		return nil
	}
	return json.Unmarshal(data, (*string)(q))
}

var (
	quantityPattern  = regexp.MustCompile(`^[0-9]+(\.[0-9]+)?(m|k|M|G|T|P|Ki|Mi|Gi|Ti|Pi)?$`)
	namespacePattern = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)
	// namePattern is that of most objects: a DNS subdomain.
	namePattern  = regexp.MustCompile(`^[a-z0-9]([a-z0-9.-]{0,251}[a-z0-9])?$`)
	labelPattern = regexp.MustCompile(`^([a-z0-9]([a-z0-9.-]{0,251}[a-z0-9])?/)?[A-Za-z0-9]([A-Za-z0-9_.-]{0,61}[A-Za-z0-9])?$`)
	valuePattern = regexp.MustCompile(`^([A-Za-z0-9]([A-Za-z0-9_.-]{0,61}[A-Za-z0-9])?)?$`)
)

// pullPolicies are Kubernetes' names of the pull settings.
var pullPolicies = map[string]string{"": "", "missing": "IfNotPresent", "always": "Always", "never": "Never"}

func parseConfig(raw json.RawMessage) (Config, error) {
	var config Config
	if len(bytes.TrimSpace(raw)) == 0 || string(bytes.TrimSpace(raw)) == "null" {
		raw = json.RawMessage(`{}`)
	}
	fail := func(format string, args ...any) (Config, error) {
		return Config{}, fmt.Errorf("kubernetes slot config: "+format, args...)
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&config); err != nil {
		return fail("%w", err)
	}
	if config.Image == "" {
		return fail("image is required")
	}
	for name, value := range map[string]string{"image": config.Image, "context": config.Context, "kubectl": config.Kubectl} {
		if strings.HasPrefix(value, "-") || strings.TrimSpace(value) != value || strings.ContainsAny(value, "\x00\n\r") {
			return fail("invalid %s %q", name, value)
		}
	}
	if file := config.Kubeconfig; file != "" && (!path.IsAbs(file) || path.Clean(file) != file || strings.ContainsAny(file, "\x00\n\r")) {
		return fail("kubeconfig must be a clean absolute path: %q", file)
	}
	if config.Namespace != "" && !namespacePattern.MatchString(config.Namespace) {
		return fail("invalid namespace %q", config.Namespace)
	}
	for name, value := range map[string]string{"service_account": config.ServiceAccount, "runtime_class": config.RuntimeClass} {
		if value != "" && !namePattern.MatchString(value) {
			return fail("invalid %s %q", name, value)
		}
	}
	for _, secret := range config.ImagePullSecrets {
		if !namePattern.MatchString(secret) {
			return fail("invalid image_pull_secrets entry %q", secret)
		}
	}
	if _, ok := pullPolicies[config.Pull]; !ok {
		return fail("pull must be missing, always or never")
	}
	for key, value := range config.NodeSelector {
		if !labelPattern.MatchString(key) || !valuePattern.MatchString(value) {
			return fail("invalid node_selector %s=%s", key, value)
		}
	}
	for _, t := range config.Tolerations {
		switch {
		case t.Key != "" && !labelPattern.MatchString(t.Key), !valuePattern.MatchString(t.Value):
			return fail("invalid toleration of %q=%q", t.Key, t.Value)
		case t.Operator != "" && t.Operator != "Equal" && t.Operator != "Exists":
			return fail("a toleration's operator is Equal or Exists, not %q", t.Operator)
		case t.Operator == "Exists" && t.Value != "", t.Operator != "Exists" && t.Key == "":
			return fail("a toleration has a key and a value, or the operator Exists and no value")
		case t.Effect != "" && t.Effect != "NoSchedule" && t.Effect != "PreferNoSchedule" && t.Effect != "NoExecute":
			return fail("a toleration's effect is NoSchedule, PreferNoSchedule or NoExecute, not %q", t.Effect)
		}
	}
	for name, value := range map[string]Quantity{"cpus": config.CPUs, "memory": config.Memory, "storage": config.Storage, "cpus_limit": config.CPUsLimit, "memory_limit": config.MemoryLimit, "storage_limit": config.StorageLimit} {
		if value != "" && !quantityPattern.MatchString(string(value)) {
			return fail("invalid %s %q; give an amount such as 500m or 2Gi", name, value)
		}
	}
	return config, nil
}
