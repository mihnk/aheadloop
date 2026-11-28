package executor

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"regexp"
	"strings"
)

// maxDockerfileHeader bounds how much of a Dockerfile's leading comment
// block is read to look for parser directives.
const maxDockerfileHeader = 1 << 20

// syntaxDirective matches a "syntax" parser directive in any comment style
// BuildKit recognises before the first instruction ("# syntax=",
// "#syntax =", "// syntax=", "/* syntax= */"), case-insensitively.
var syntaxDirective = regexp.MustCompile(`(?i)^(#|//|/\*)\s*syntax\s*=`)

// officialFrontend is the one frontend a "# syntax=" directive may name:
// Docker's own Dockerfile frontend (docker/dockerfile, optionally with a tag
// and digest), the same frontend as the builder's built-in one, which
// honours the forced network mode. Any other image is refused.
var officialFrontend = regexp.MustCompile(`^(docker\.io/)?docker/dockerfile(:[A-Za-z0-9._-]{1,64})?(@sha256:[0-9a-f]{64})?$`)

// CheckBuildFrontend refuses builds that could select a Dockerfile
// frontend other than the builder's built-in one: a "syntax" parser
// directive at the top of the Dockerfile, or the BUILDKIT_SYNTAX build
// argument. Either makes BuildKit run an arbitrary frontend image, which
// decides how RUN steps execute (including their network mode), so the
// no-network guarantee of builds would rest on repository content.
// Only Docker's official frontend (officialFrontend) may be named by a "#"
// directive; any other frontend, and the build argument, are refused.
//
// The Dockerfile is read through an os.Root of the (private) build context:
// a link out of the context, a non-regular file or an unreadable file is
// refused. The check is conservative: it scans the whole leading block of
// blank and comment lines (BuildKit looks only at its first lines), refuses
// JSON or C-style comment headers outright, and refuses a header longer
// than maxDockerfileHeader.
func CheckBuildFrontend(contextDir, dockerfile string, args map[string]string) error {
	for k := range args {
		if strings.EqualFold(k, "BUILDKIT_SYNTAX") {
			return errors.New("the BUILDKIT_SYNTAX build argument is not allowed: it selects another Dockerfile frontend")
		}
	}
	if dockerfile == "" {
		dockerfile = "Dockerfile"
	}
	name := path.Clean(dockerfile)
	if path.IsAbs(name) || name == "." || name == ".." || strings.HasPrefix(name, "../") {
		return errors.New("the Dockerfile must be inside the build context")
	}
	root, err := os.OpenRoot(contextDir)
	if err != nil {
		return fmt.Errorf("build context: %w", err)
	}
	defer root.Close()
	// Stat before opening: opening a FIFO would block.
	if fi, err := root.Stat(name); err != nil {
		return fmt.Errorf("Dockerfile: %w", err)
	} else if !fi.Mode().IsRegular() {
		return fmt.Errorf("Dockerfile %s is not a regular file", dockerfile)
	}
	f, err := root.Open(name)
	if err != nil {
		return fmt.Errorf("Dockerfile: %w", err)
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return fmt.Errorf("Dockerfile: %w", err)
	}
	if !fi.Mode().IsRegular() {
		return fmt.Errorf("Dockerfile %s is not a regular file", dockerfile)
	}
	return checkDockerfileHeader(f)
}

func checkDockerfileHeader(r io.Reader) error {
	br := bufio.NewReader(io.LimitReader(r, maxDockerfileHeader+1))
	read := 0
	first := true
	directives := 0
	for {
		line, err := br.ReadBytes('\n')
		read += len(line)
		if read > maxDockerfileHeader {
			return fmt.Errorf("the Dockerfile's leading comment block is longer than %d bytes", maxDockerfileHeader)
		}
		if first {
			line = bytes.TrimPrefix(line, []byte("\xef\xbb\xbf")) // UTF-8 byte order mark
			first = false
		}
		l := bytes.TrimSpace(line)
		switch {
		case len(l) == 0:
		case syntaxDirective.Match(l):
			value := strings.TrimSpace(string(l[bytes.IndexByte(l, '=')+1:]))
			directives++
			if l[0] != '#' || directives > 1 || !officialFrontend.MatchString(value) {
				return fmt.Errorf("the Dockerfile selects the frontend %q with a syntax directive; Aheadloop builds accept only Docker's official frontend (docker/dockerfile[:tag][@digest]) or none", value)
			}
		case l[0] == '{' || bytes.HasPrefix(l, []byte("//")) || bytes.HasPrefix(l, []byte("/*")):
			// Not a Dockerfile instruction: BuildKit reads directives from
			// such headers too (JSON, C-style comments).
			return errors.New("the Dockerfile starts with a JSON or C-style header, which can carry parser directives")
		case l[0] == '#':
		default:
			return nil // the first instruction: no directive follows
		}
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return fmt.Errorf("Dockerfile: %w", err)
		}
	}
}
