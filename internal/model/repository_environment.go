package model

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
)

// RepositoryEnvironment is a registered repository's environment variables,
// which Wi sets for the agents, setup commands and commands it starts in
// the repository's checkouts. Values may be secrets.
type RepositoryEnvironment struct {
	RepositoryID string `json:"repository_id"`
	// Name is empty for the repository's default environment, which every
	// item of the repository gets; a named one is chosen per item.
	Name        string `json:"name,omitempty"`
	Description string `json:"description,omitempty"`
	// MinIsolation is the least isolation (none, process, container, vm) a
	// placement must have for an item that holds the environment to start.
	MinIsolation string `json:"min_isolation,omitempty"`
	// Hosts are the hosts its access is for. Recorded, not yet enforced:
	// that needs a placement whose network goes through wi's proxy.
	Hosts    []string `json:"hosts,omitempty"`
	Revision uint64   `json:"revision"`
	Vars     []EnvVar `json:"vars"`
	// ChangedAt is when the variables last changed; agents started earlier
	// run with the previous ones.
	ChangedAt *time.Time `json:"changed_at,omitempty"`
}

// EnvVar is one environment variable. It holds either a value or, with
// Secret, the name of a daemon-stored secret whose value it takes when a
// process starts; the record never holds that value.
type EnvVar struct {
	Key    string `json:"key"`
	Value  string `json:"value"`
	Secret string `json:"secret,omitempty"`
}

// SecretRefs maps the variables of vars that refer to stored secrets to
// those secrets' names.
func SecretRefs(vars []EnvVar) map[string]string {
	var refs map[string]string
	for _, v := range vars {
		if v.Secret == "" {
			continue
		}
		if refs == nil {
			refs = map[string]string{}
		}
		refs[v.Key] = v.Secret
	}
	return refs
}

var envKey = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// ValidEnvKey accepts a shell variable name.
func ValidEnvKey(key string) error {
	if len(key) > 256 || !envKey.MatchString(key) {
		return fmt.Errorf("%q is not a valid variable name: use letters, digits and _, not starting with a digit", key)
	}
	return nil
}

// ValidEnv checks variables: valid names, each once, values without NUL.
func ValidEnv(vars []EnvVar) error {
	seen := map[string]bool{}
	for _, v := range vars {
		if err := ValidEnvKey(v.Key); err != nil {
			return err
		}
		if strings.HasPrefix(v.Key, "WI_") || v.Key == "TMUX" || v.Key == "TMUX_PANE" {
			return fmt.Errorf("%s is reserved for Wi and tmux", v.Key)
		}
		if seen[v.Key] {
			return fmt.Errorf("%s is set twice", v.Key)
		}
		seen[v.Key] = true
		if v.Secret != "" {
			if v.Value != "" {
				return fmt.Errorf("%s refers to secret %s and cannot also have a value", v.Key, v.Secret)
			}
			if !ValidSecretName(v.Secret) {
				return fmt.Errorf("%s refers to %q, which is not a valid secret name", v.Key, v.Secret)
			}
			continue
		}
		if strings.ContainsRune(v.Value, 0) || len(v.Value) > 64<<10 {
			return fmt.Errorf("the value of %s must be text of at most 64 KiB", v.Key)
		}
	}
	return nil
}

// MergeEnv updates vars with set, keeping their order and appending new
// keys, then removes unset.
func MergeEnv(vars, set []EnvVar, unset []string) []EnvVar {
	result := slices.Clone(vars)
	for _, v := range set {
		if at := slices.IndexFunc(result, func(e EnvVar) bool { return e.Key == v.Key }); at >= 0 {
			result[at] = v
		} else {
			result = append(result, v)
		}
	}
	return slices.DeleteFunc(result, func(e EnvVar) bool { return slices.Contains(unset, e.Key) })
}

// EnvChanges names the keys added, changed or removed from before to after,
// in order; a reordering alone changes nothing.
func EnvChanges(before, after []EnvVar) []string {
	old := map[string]EnvVar{}
	for _, v := range before {
		old[v.Key] = v
	}
	changed := []string{}
	for _, v := range after {
		if previous, ok := old[v.Key]; !ok || previous != v {
			changed = append(changed, v.Key)
		}
		delete(old, v.Key)
	}
	for _, v := range before {
		if _, removed := old[v.Key]; removed {
			changed = append(changed, v.Key)
		}
	}
	return changed
}

// DefaultEnvironment names the repository's default environment, its
// variables, in commands and the API.
const DefaultEnvironment = "default"

var environmentName = regexp.MustCompile(`^[a-z][a-z0-9-]{0,62}$`)

// ValidEnvironmentName accepts a named environment's name: a lowercase
// letter, then lowercase letters, digits and hyphens. "default" names the
// repository's default environment and is not a name to create.
func ValidEnvironmentName(name string) bool {
	return environmentName.MatchString(name) && name != DefaultEnvironment
}

// ValidHost accepts a host name an environment's access is for.
func ValidHost(host string) bool {
	return host != "" && len(host) <= 253 && strings.TrimSpace(host) == host && !strings.ContainsAny(host, "/:@ \t\n\r\x00") && strings.Contains(host, ".")
}

// Validate checks a named environment's settings.
func (e RepositoryEnvironment) ValidateSettings() error {
	if e.Name != "" && !ValidEnvironmentName(e.Name) {
		return fmt.Errorf("environment name must start with a lowercase letter and contain only lowercase letters, digits and '-' (and not be %q)", DefaultEnvironment)
	}
	if len([]rune(e.Description)) > 500 {
		return fmt.Errorf("environment description exceeds 500 characters")
	}
	if e.MinIsolation != "" && IsolationRank(e.MinIsolation) < 0 {
		return fmt.Errorf("unknown isolation %q: use none, process, container or vm", e.MinIsolation)
	}
	if len(e.Hosts) > 64 {
		return fmt.Errorf("an environment names at most 64 hosts")
	}
	for _, host := range e.Hosts {
		if !ValidHost(host) {
			return fmt.Errorf("invalid host %q: name a host such as logs.example.com", host)
		}
	}
	return nil
}

// RequiredIsolation is the least isolation an item holding the environment
// needs: its own setting, or process when it holds a secret.
func (e RepositoryEnvironment) RequiredIsolation() string {
	if e.MinIsolation != "" {
		return e.MinIsolation
	}
	if len(SecretRefs(e.Vars)) > 0 {
		return "process"
	}
	return "none"
}
