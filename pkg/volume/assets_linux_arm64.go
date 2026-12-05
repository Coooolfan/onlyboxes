//go:build linux && arm64

package volume

import _ "embed"

//go:embed assets/linux_arm64.tar.gz
var archive []byte
