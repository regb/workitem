//go:build !unix

package diskspace

import "errors"

func statfs(string) (Usage, error) {
	return Usage{}, errors.New("free space is not read on this platform")
}
