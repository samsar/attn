package own

import _ "embed"

var (
	//go:embed linux-arm64.gz
	gzipped []byte
	//go:embed linux-arm64.sha256
	sum string
)
