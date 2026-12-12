package provider

import (
	"bufio"
	"io"
)

// Bound each NDJSON line and the aggregate size of a multi-line SSE event.
const maxEventBytes = 256 << 10

func streamLines(body io.Reader) *bufio.Scanner {
	scanner := bufio.NewScanner(body)
	scanner.Buffer(make([]byte, 4096), maxEventBytes)
	return scanner
}

// EOF without the provider's explicit terminal marker is a truncated stream.
func incomplete(scanner *bufio.Scanner) error {
	if err := scanner.Err(); err != nil {
		return transportError(err)
	}
	return Failure(503)
}
