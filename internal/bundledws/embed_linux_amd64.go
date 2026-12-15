//go:build ccstand_bundled_dws && linux && amd64

package bundledws

import _ "embed"

//go:embed assets/linux_amd64/dws
var embeddedDWS []byte

func init() {
	payload = embeddedDWS
}
