//go:build ccstand_bundled_dws && windows && arm64

package bundledws

import _ "embed"

//go:embed assets/windows_arm64/dws.exe
var embeddedDWS []byte

func init() {
	payload = embeddedDWS
}
