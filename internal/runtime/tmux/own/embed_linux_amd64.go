package own

import _ "embed"

var (
	//go:embed linux-amd64.gz
	gzipped []byte
	//go:embed linux-amd64.sha256
	sum string
)
