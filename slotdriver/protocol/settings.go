package slotprotocol

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
)

// Setting types: how a value given as text is read, and how it is shown.
const (
	TypeString  = "string"
	TypeInteger = "integer"
	TypeBoolean = "boolean"
	TypeList    = "list"
	TypeMap     = "map"
)

// Setting describes one key of a driver's configuration, for the people who
// write placement profiles. It does not replace config.validate.
type Setting struct {
	Name        string `json:"name"`
	Type        string `json:"type"`
	Description string `json:"description,omitempty"`
	Required    bool   `json:"required,omitempty"`
	// Values are the only ones allowed, when they are few.
	Values []string `json:"values,omitempty"`
	// Secret: a profile names a secret of the daemon's instead of giving a
	// value, which anyone who may view the profile would see. The driver
	// never finds the setting in its configuration: on every operation it
	// reads the value with SecretValue. It must not pass it on to a slot.
	Secret bool `json:"secret,omitempty"`
}

// SecretVariable is the environment variable of the driver's process that
// carries the value of a secret setting.
func SecretVariable(setting string) string {
	return "WI_SETTING_" + strings.ToUpper(setting)
}

// SecretValue is the value of a secret setting, or "" when the profile
// leaves it out.
func SecretValue(setting string) string { return os.Getenv(SecretVariable(setting)) }

// Validate checks a description a driver returned.
func (d Description) Validate() error {
	if d.Name == "" {
		return fmt.Errorf("omitted its name")
	}
	switch d.Capabilities.Isolation {
	case "none", "process", "container", "vm":
	default:
		return fmt.Errorf("reported unknown isolation %q", d.Capabilities.Isolation)
	}
	seen := map[string]bool{}
	for _, setting := range d.Settings {
		if !validSettingName(setting.Name) {
			return fmt.Errorf("described a setting with the invalid name %q: use lowercase letters, digits and _", setting.Name)
		}
		if seen[setting.Name] {
			return fmt.Errorf("described the setting %s twice", setting.Name)
		}
		seen[setting.Name] = true
		switch setting.Type {
		case TypeString, TypeInteger, TypeBoolean, TypeList, TypeMap:
		default:
			return fmt.Errorf("described the setting %s with unknown type %q", setting.Name, setting.Type)
		}
		if setting.Secret && setting.Type != TypeString {
			return fmt.Errorf("described the secret setting %s with type %q: a secret is a string", setting.Name, setting.Type)
		}
	}
	return nil
}

func validSettingName(name string) bool {
	return name == strings.ToLower(name) && validEnvName(name)
}

// secretKey marks a setting's value that names a secret. No driver's own
// setting has such a key.
const secretKey = "$secret"

// SecretReference is the value of a secret setting in a profile's
// configuration: the name of a secret, never its value.
func SecretReference(name string) map[string]any { return map[string]any{secretKey: name} }

// SplitSecrets separates a profile's configuration into what the driver is
// sent and the secrets its settings name, by setting.
func SplitSecrets(config json.RawMessage) (json.RawMessage, map[string]string, error) {
	if !strings.Contains(string(config), secretKey) {
		return config, nil, nil
	}
	var values map[string]json.RawMessage
	if err := json.Unmarshal(config, &values); err != nil {
		return nil, nil, err
	}
	secrets := map[string]string{}
	for key, value := range values {
		var reference map[string]json.RawMessage
		if json.Unmarshal(value, &reference) != nil || reference[secretKey] == nil {
			continue
		}
		var name string
		if len(reference) != 1 || json.Unmarshal(reference[secretKey], &name) != nil || name == "" {
			return nil, nil, fmt.Errorf("setting %s does not name one secret", key)
		}
		secrets[key] = name
		delete(values, key)
	}
	if len(secrets) == 0 {
		return config, nil, nil
	}
	rest, err := json.Marshal(values)
	return rest, secrets, err
}
