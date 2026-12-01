package claude

import "encoding/json"

// errorCode is a transcript record's error field. Assistant replies carry a
// code such as rate_limit; system records such as api_error carry the
// error's details as an object, which wi does not need. A record is never
// rejected for its error's shape: anything but a string reads as no code.
type errorCode string

func (c *errorCode) UnmarshalJSON(data []byte) error {
	var code string
	if json.Unmarshal(data, &code) == nil {
		*c = errorCode(code)
		return nil
	}
	*c = ""
	return nil
}
