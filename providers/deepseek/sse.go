package deepseek

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"strings"
)

// sseScanner is a minimal SSE parser for DeepSeek's stream, which emits
// one `data: <json>` line per chunk and uses a blank line as a frame
// separator. event: headers are accepted and ignored.
type sseScanner struct {
	s *bufio.Scanner

	// frames counts the data: frames seen; stray keeps the start of what
	// arrived that was not SSE at all. A 2xx body that is a plain JSON
	// completion, an error envelope or an HTML page used to read as an
	// empty stream, which the consumer took for an empty answer.
	frames int
	stray  strings.Builder
}

// noStream reports whether the body ended without a single SSE frame, and
// what it held instead, so the failure names the body rather than nothing.
func (s *sseScanner) noStream() (string, bool) {
	if s.frames > 0 {
		return "", false
	}
	return strings.TrimSpace(s.stray.String()), true
}

// strayLimit caps how much of a non-SSE body is kept for the error.
const strayLimit = 240

func (s *sseScanner) keepStray(line string) {
	if s.stray.Len() >= strayLimit {
		return
	}
	if s.stray.Len() > 0 {
		s.stray.WriteByte(' ')
	}
	room := strayLimit - s.stray.Len()
	if len(line) > room {
		line = line[:room] + "…"
	}
	s.stray.WriteString(line)
}

// maxSSELine caps one line of the event stream.
const maxSSELine = 64 << 20

func newSSEScanner(r io.Reader) *sseScanner {
	sc := bufio.NewScanner(r)
	// A provider tool result arrives whole in one event (a fetched PDF
	// comes back as base64), so a line may be tens of MiB; the buffer
	// grows only as far as a line needs.
	sc.Buffer(make([]byte, 0, 64*1024), maxSSELine)
	return &sseScanner{s: sc}
}

// nextLine returns the JSON payload of the next `data:` frame as a string.
// Multi-line data: payloads are joined with '\n'. Returns ok=false with
// err=nil at EOF.
func (s *sseScanner) nextLine() (string, bool, error) {
	var buf bytes.Buffer
	collected := false
	for s.s.Scan() {
		line := s.s.Text()
		if line == "" {
			if collected {
				return buf.String(), true, nil
			}
			continue
		}
		if strings.HasPrefix(line, ":") {
			continue
		}
		// event: headers are accepted but ignored — galdor doesn't need
		// them for this stream.
		if strings.HasPrefix(line, "event:") {
			continue
		}
		if strings.HasPrefix(line, "data: ") {
			if collected {
				buf.WriteByte('\n')
			}
			buf.WriteString(line[len("data: "):])
			collected = true
			s.frames++
			continue
		}
		if strings.HasPrefix(line, "data:") {
			if collected {
				buf.WriteByte('\n')
			}
			buf.WriteString(strings.TrimPrefix(line, "data:"))
			collected = true
			s.frames++
			continue
		}
		if strings.HasPrefix(line, "id:") || strings.HasPrefix(line, "retry:") {
			continue
		}
		s.keepStray(line)
	}
	if err := s.s.Err(); err != nil {
		return "", false, fmt.Errorf("sse scan: %w", err)
	}
	if collected {
		return buf.String(), true, nil
	}
	return "", false, nil
}

// noStreamError describes a successful response that was not a stream.
func noStreamError(name, body string) error {
	if body == "" {
		return fmt.Errorf("%s: the endpoint answered without a stream and with an empty body", name)
	}
	return fmt.Errorf("%s: the endpoint answered without a stream: %s", name, body)
}
