// Command cshared builds Nagare's embedded mobile Go core as a C shared library:
//
//	CGO_ENABLED=1 GOOS=android GOARCH=arm64 go build -buildmode=c-shared \
//	    -o libnagarecore.so ./internal/mobile/cshared
//
// All exported C ABI symbols (nagare_mobile_*) are defined in internal/mobile/cabi.go.
package main

import _ "github.com/nagare-project/nagare/internal/mobile"

func main() {}
