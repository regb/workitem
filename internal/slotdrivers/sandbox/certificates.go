package sandbox

import (
	"os"
	"path/filepath"
)

// certificateVariables name the certificate bundle TLS clients load in
// place of the system's: Nix's programs find none without one, so HTTPS
// fails in a slot that runs them.
var certificateVariables = []string{"SSL_CERT_FILE", "NIX_SSL_CERT_FILE", "CURL_CA_BUNDLE", "REQUESTS_CA_BUNDLE", "NODE_EXTRA_CA_CERTS", "GIT_SSL_CAINFO"}

// lookupEnv reads the daemon's environment.
var lookupEnv = os.LookupEnv

// certificates are the certificate variables the daemon has, each naming a
// regular file nothing protects: a slot gets the variable and may read the
// file. A certificate bundle is public.
func (d Driver) certificates() map[string]string {
	out := map[string]string{}
	for _, name := range certificateVariables {
		path, ok := lookupEnv(name)
		if !ok || !filepath.IsAbs(path) {
			continue
		}
		info, err := os.Stat(path)
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		if err := d.Protected.check(path); err != nil || d.protectedRoot(path) {
			continue
		}
		if resolved, err := filepath.EvalSymlinks(path); err != nil || d.Protected.check(resolved) != nil || d.protectedRoot(resolved) {
			continue
		}
		out[name] = filepath.Clean(path)
	}
	return out
}
