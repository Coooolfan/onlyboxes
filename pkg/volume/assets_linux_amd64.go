//go:build linux && amd64

package volume

import _ "embed"

//go:embed assets/linux_amd64.tar.gz
var archive []byte
