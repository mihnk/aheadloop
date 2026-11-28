package main

import (
	_ "embed"
	"fmt"
	"io/fs"

	"github.com/mihnk/aheadloop/internal/webui"
)

// The Go standard library and runtime are compiled into the binary; their
// license (BSD-3-Clause) requires its notice in binary distributions. The
// copy is checked against the toolchain's own LICENSE by TestGoLicenseMatchesToolchain.
//
//go:embed notices/go-LICENSE
var goLicense string

// Aheadloop's own license (Apache-2.0), a copy of the repository's LICENSE
// checked by TestAheadloopLicenseMatchesRepository.
//
//go:embed notices/aheadloop-LICENSE
var aheadloopLicense string

// uiNoticesFile is written next to the console bundle by
// frontend/third-party-notices.ts.
const uiNoticesFile = "THIRD_PARTY_NOTICES.txt"

// licenseNotices returns every third-party notice of this binary. An embedded
// console without its notices file is a build error (the notices must travel
// with the bundle), reported instead of a partial text.
func licenseNotices() (string, error) {
	const rule = "==============================================================================="
	out := "License notices of the aheadloop binary\n" + rule + "\n\n" +
		"Aheadloop is licensed under the Apache License, Version 2.0:\n\n" + aheadloopLicense + "\n" + rule + "\n" +
		"Third-party software in the binary\n\n" +
		"The Go standard library and runtime (https://go.dev), compiled into the binary:\n\n" +
		goLicense + "\n"
	ui := webui.Embedded()
	if _, err := fs.Stat(ui, "index.html"); err != nil {
		return out + rule + "\nThis binary has no embedded web console; it contains no other third-party code.\n", nil
	}
	notices, err := fs.ReadFile(ui, uiNoticesFile)
	if err != nil {
		return "", fmt.Errorf("the embedded web console has no %s: rebuild it with `make build-ui`", uiNoticesFile)
	}
	return out + rule + "\n" + string(notices), nil
}

func (c *cli) cmdLicenses() error {
	text, err := licenseNotices()
	if err != nil {
		return fail(exitInternal, "%v", err)
	}
	return c.print(map[string]string{"notices": text}, func() { fmt.Fprint(c.out, text) })
}
