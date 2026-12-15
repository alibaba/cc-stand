package codex

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
)

const appServerDisplayBytes = 64 * 1024
const appServerDisplayOmitted = "[展示内容过大，后续已省略]"

var errAppServerInvalidJSON = errors.New("invalid app-server JSON line")
var errAppServerLineEnd = errors.New("end of app-server JSON line")

// appServerJSONReader projects the display-only fields of params.item while
// consuming a JSON line. In particular, it never materializes a whole image or
// tool result just to truncate it later. Control fields are copied unchanged.
// The small parser validates discarded values too; truncation must not turn a
// malformed message into a valid completion/approval event.
type appServerJSONReader struct {
	r     *bufio.Reader
	ctx   context.Context
	reads uint64
}

type appServerJSONBuffer struct {
	data     []byte
	limit    int // zero means unlimited (control fields)
	overflow bool
}

func (b *appServerJSONBuffer) put(c byte) {
	if b.limit > 0 && len(b.data) >= b.limit {
		b.overflow = true
		return
	}
	b.data = append(b.data, c)
}

func newAppServerJSONReader(ctx context.Context, r io.Reader) *appServerJSONReader {
	return &appServerJSONReader{r: bufio.NewReaderSize(r, 64*1024), ctx: ctx}
}

func (p *appServerJSONReader) peek() (byte, error) {
	// Checking periodically also permits cancellation while draining a large
	// in-memory result. Closing the session unblocks an underlying pipe read.
	p.reads++
	if p.reads%4096 == 1 {
		if err := p.ctx.Err(); err != nil {
			return 0, err
		}
	}
	b, err := p.r.Peek(1)
	if err != nil {
		return 0, err
	}
	if b[0] == '\n' {
		return 0, errAppServerLineEnd
	}
	return b[0], nil
}

func (p *appServerJSONReader) take(out *appServerJSONBuffer) (byte, error) {
	c, err := p.peek()
	if err == nil {
		p.takeBuffered(out)
	}
	return c, err
}

// Called only after a successful peek, so the byte is already buffered.
func (p *appServerJSONReader) takeBuffered(out *appServerJSONBuffer) {
	c, _ := p.r.ReadByte()
	out.put(c)
}

func (p *appServerJSONReader) space() (byte, error) {
	for {
		c, err := p.peek()
		if err != nil || (c != ' ' && c != '\t' && c != '\r') {
			return c, err
		}
		_, _ = p.r.ReadByte()
	}
}

func (p *appServerJSONReader) next() ([]byte, error) {
	if err := p.ctx.Err(); err != nil {
		return nil, err
	}
	for {
		_, err := p.space()
		if errors.Is(err, errAppServerLineEnd) {
			_, _ = p.r.ReadByte()
			continue // Empty lines, as with the old reader, carry no event.
		}
		if err != nil {
			return nil, err
		}
		break
	}
	var out appServerJSONBuffer
	err := p.value(&out, 0, 0)
	if err == nil {
		_, err = p.space()
		if errors.Is(err, errAppServerLineEnd) {
			_, _ = p.r.ReadByte()
			return out.data, nil
		}
		if errors.Is(err, io.EOF) {
			return out.data, nil // A complete last frame need not end in '\n'.
		}
		if err == nil {
			err = errAppServerInvalidJSON // Extra data after the root value.
		}
	}
	if !errors.Is(err, errAppServerInvalidJSON) && !errors.Is(err, errAppServerLineEnd) && !errors.Is(err, io.EOF) {
		return nil, err
	}
	// Drain this frame only. A malformed (possibly oversized) display value
	// must not poison the next independent JSON-RPC message.
	for {
		if err := p.ctx.Err(); err != nil {
			return nil, err
		}
		_, drainErr := p.r.ReadSlice('\n')
		if errors.Is(drainErr, bufio.ErrBufferFull) {
			continue
		}
		if drainErr != nil && !errors.Is(drainErr, io.EOF) {
			return nil, drainErr
		}
		return nil, errAppServerInvalidJSON
	}
}

// path: 0=root, 1=params, 2=params.item, 3=everything else. Only these exact
// schema paths are projected; identically named fields inside approval params,
// RPC responses, nested tool arguments and final agent text are not rewritten.
func (p *appServerJSONReader) value(out *appServerJSONBuffer, path, depth int) error {
	if depth > 10000 { // Same nesting ceiling as encoding/json.
		return errAppServerInvalidJSON
	}
	c, err := p.space()
	if err != nil {
		return err
	}
	switch c {
	case '{', '[':
		p.takeBuffered(out)
		close := byte('}')
		if c == '[' {
			close = ']'
		}
		next, err := p.space()
		if err != nil {
			return err
		}
		if next == close {
			p.takeBuffered(out)
			return nil
		}
		for {
			childPath, display := 3, false
			if c == '{' {
				var key appServerJSONBuffer
				key.limit = 128 // Only short schema keys need to be recognized.
				if err := p.str(out, &key); err != nil {
					return err
				}
				var name string
				if !key.overflow {
					_ = json.Unmarshal(key.data, &name)
				}
				if path == 0 && name == "params" {
					childPath = 1
				} else if path == 1 && name == "item" {
					childPath = 2
				} else if path == 2 {
					display = appServerDisplayField(name)
				}
				if next, err = p.space(); err != nil {
					return err
				} else if next != ':' {
					return errAppServerInvalidJSON
				}
				p.takeBuffered(out)
			}
			if display {
				field := appServerJSONBuffer{limit: appServerDisplayBytes}
				if err := p.value(&field, childPath, depth+1); err != nil {
					return err
				}
				data := field.data
				if field.overflow {
					data = appServerDisplayPrefix(data)
				}
				for _, b := range data {
					out.put(b)
				}
			} else if err := p.value(out, childPath, depth+1); err != nil {
				return err
			}
			next, err = p.space()
			if err != nil {
				return err
			}
			if next == close {
				p.takeBuffered(out)
				return nil
			}
			if next != ',' {
				return errAppServerInvalidJSON
			}
			p.takeBuffered(out)
			if _, err = p.space(); err != nil {
				return err
			}
		}
	case '"':
		return p.str(out, nil)
	case 't', 'f', 'n':
		word := map[byte]string{'t': "true", 'f': "false", 'n': "null"}[c]
		for i := range word {
			b, err := p.take(out)
			if err != nil {
				return err
			}
			if b != word[i] {
				return errAppServerInvalidJSON
			}
		}
		return nil
	default:
		return p.number(out)
	}
}

func (p *appServerJSONReader) str(out, key *appServerJSONBuffer) error {
	c, err := p.peek()
	if err != nil {
		return err
	}
	if c != '"' {
		return errAppServerInvalidJSON
	}
	p.takeBuffered(out)
	if key != nil {
		key.put('"')
	}
	for {
		c, err = p.take(out)
		if err != nil {
			return err
		}
		if key != nil {
			key.put(c)
		}
		if c == '"' {
			return nil
		}
		if c < 0x20 {
			return errAppServerInvalidJSON
		}
		if c != '\\' {
			continue
		}
		c, err = p.take(out)
		if err != nil {
			return err
		}
		if key != nil {
			key.put(c)
		}
		switch c {
		case '"', '\\', '/', 'b', 'f', 'n', 'r', 't':
		case 'u':
			for i := 0; i < 4; i++ {
				c, err = p.take(out)
				if err != nil {
					return err
				}
				if key != nil {
					key.put(c)
				}
				if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F') {
					return errAppServerInvalidJSON
				}
			}
		default:
			return errAppServerInvalidJSON
		}
	}
}

func (p *appServerJSONReader) number(out *appServerJSONBuffer) error {
	c, err := p.peek()
	if err != nil {
		return err
	}
	if c == '-' {
		p.takeBuffered(out)
		c, err = p.peek()
		if err != nil {
			return err
		}
	}
	if c == '0' {
		p.takeBuffered(out)
	} else if c >= '1' && c <= '9' {
		if err := p.digits(out); err != nil {
			return err
		}
	} else {
		return errAppServerInvalidJSON
	}
	c, err = p.numberSuffix()
	if err != nil {
		return err
	}
	if c == '.' {
		p.takeBuffered(out)
		if err := p.digits(out); err != nil {
			return err
		}
	}
	c, err = p.numberSuffix()
	if err != nil {
		return err
	}
	if c == 'e' || c == 'E' {
		p.takeBuffered(out)
		c, err = p.peek()
		if err != nil {
			return err
		}
		if c == '+' || c == '-' {
			p.takeBuffered(out)
		}
		return p.digits(out)
	}
	return nil
}

func (p *appServerJSONReader) digits(out *appServerJSONBuffer) error {
	c, err := p.peek()
	if err != nil {
		return err
	}
	if c < '0' || c > '9' {
		return errAppServerInvalidJSON
	}
	for c >= '0' && c <= '9' {
		p.takeBuffered(out)
		c, err = p.numberSuffix()
		if err != nil {
			return err
		}
	}
	return nil
}

func (p *appServerJSONReader) numberSuffix() (byte, error) {
	c, err := p.peek()
	if errors.Is(err, io.EOF) || errors.Is(err, errAppServerLineEnd) {
		return 0, nil
	}
	return c, err
}

func appServerDisplayField(name string) bool {
	switch name {
	case "aggregatedOutput", "result", "error", "contentItems", "arguments", "changes", "command":
		return true
	}
	return false
}

func appServerDisplayPrefix(raw []byte) []byte {
	prefix := string(raw)
	if len(raw) > 0 && raw[0] == '"' {
		// A raw prefix can stop in a JSON escape. Back off at most one escape
		// (six bytes), close the string and decode it to retain the error's
		// original first line rather than a doubly escaped JSON representation.
		for back := 0; back <= 6 && back < len(raw); back++ {
			candidate := append(append([]byte(nil), raw[:len(raw)-back]...), '"')
			if json.Unmarshal(candidate, &prefix) == nil {
				break
			}
		}
	}
	data, _ := json.Marshal(truncate(strings.TrimSpace(prefix), 500) + "\n" + appServerDisplayOmitted)
	return data
}

func appServerToolPreview(text string) string {
	preview := truncate(strings.TrimSpace(text), 500)
	if strings.Contains(text, appServerDisplayOmitted) && !strings.Contains(preview, appServerDisplayOmitted) {
		preview += "\n" + appServerDisplayOmitted
	}
	return preview
}
