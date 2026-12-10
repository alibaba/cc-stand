//go:build ccstand_bundled_dws && windows && amd64

package bundledws

import _ "embed"

//go:embed assets/windows_amd64/dws.exe
var embeddedDWS []byte

func init() {
	payload = embeddedDWS
}
