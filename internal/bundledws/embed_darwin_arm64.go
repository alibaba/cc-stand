//go:build ccstand_bundled_dws && darwin && arm64

package bundledws

import _ "embed"

//go:embed assets/darwin_arm64/dws
var embeddedDWS []byte

func init() {
	payload = embeddedDWS
}
