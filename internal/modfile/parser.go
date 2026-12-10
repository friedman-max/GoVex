package modfile

import (
	"fmt"
	"strings"
	"unicode"

	"github.com/newoxanamerym/GoVex/internal/diag"
)

// Parse parses the contents of a _mod.gox file and validates alias keys (E010-E013).
func Parse(src string) (*ModFile, error) {
	return ParseWithName(FileName, src)
}

// ParseWithName parses a _mod.gox file using fileName for diagnostic locations.
func ParseWithName(fileName, src string) (*ModFile, error) {
	p := &modParser{file: fileName, src: src, line: 1, col: 1}
	mf := &ModFile{
		FileName: fileName,
		Aliases:  make(map[string]string),
	}

	if err := p.skipWhitespaceAndComments(); err != nil {
		return nil, err
	}
	if p.eof() {
		return mf, nil
	}

	kw := p.readIdent()
	if kw != "map" {
		return nil, p.errf("expected 'map' block, got %q", kw)
	}
	if err := p.skipWhitespaceAndComments(); err != nil {
		return nil, err
	}
	if !p.consume('{') {
		return nil, p.errf("expected '{' after 'map'")
	}

	var errs diag.List
	definedLine := make(map[string]int)

	for {
		if err := p.skipWhitespaceAndComments(); err != nil {
			return nil, err
		}
		if p.eof() {
			return nil, p.errf("unterminated 'map' block: missing '}'")
		}
		if p.consume('}') {
			break
		}

		aliasLine, aliasCol := p.line, p.col
		alias := p.readIdent()
		if alias == "" {
			return nil, p.errf("expected alias identifier in map block")
		}
		if err := p.skipWhitespaceAndComments(); err != nil {
			return nil, err
		}
		if !p.consumeString("->") {
			return nil, p.errf("expected '->' after alias %q", alias)
		}
		if err := p.skipWhitespaceAndComments(); err != nil {
			return nil, err
		}
		targetCol := p.col
		target, err := p.readQuotedString()
		if err != nil {
			return nil, err
		}

		// Rule 2: Key validation (E010, E011, E012, E013)
		if d := validateAliasKey(fileName, alias, aliasLine, aliasCol, definedLine); d != nil {
			errs = append(errs, *d)
		} else {
			definedLine[alias] = aliasLine
			mf.Aliases[alias] = target
		}

		mf.Entries = append(mf.Entries, Entry{
			Alias:     alias,
			Target:    target,
			Line:      aliasLine,
			Col:       aliasCol,
			TargetCol: targetCol,
		})

		if err := p.skipWhitespaceAndComments(); err != nil {
			return nil, err
		}
		p.consume(',')
		p.consume(';')
	}

	if err := p.skipWhitespaceAndComments(); err != nil {
		return nil, err
	}
	if !p.eof() {
		return nil, p.errf("unexpected trailing content after 'map' block")
	}

	if errs.HasErrors() {
		return nil, errs
	}
	return mf, nil
}

type modParser struct {
	file string
	src  string
	pos  int
	line int
	col  int
}

func (p *modParser) eof() bool {
	return p.pos >= len(p.src)
}

func (p *modParser) peek() byte {
	if p.eof() {
		return 0
	}
	return p.src[p.pos]
}

func (p *modParser) advance() byte {
	ch := p.src[p.pos]
	p.pos++
	if ch == '\n' {
		p.line++
		p.col = 1
	} else {
		p.col++
	}
	return ch
}

func (p *modParser) consume(ch byte) bool {
	if !p.eof() && p.src[p.pos] == ch {
		p.advance()
		return true
	}
	return false
}

func (p *modParser) consumeString(s string) bool {
	if strings.HasPrefix(p.src[p.pos:], s) {
		for i := 0; i < len(s); i++ {
			p.advance()
		}
		return true
	}
	return false
}

func (p *modParser) skipWhitespaceAndComments() error {
	for !p.eof() {
		ch := p.peek()
		if unicode.IsSpace(rune(ch)) {
			p.advance()
			continue
		}
		if strings.HasPrefix(p.src[p.pos:], "//") {
			for !p.eof() && p.peek() != '\n' {
				p.advance()
			}
			continue
		}
		if strings.HasPrefix(p.src[p.pos:], "/*") {
			line, col := p.line, p.col
			p.advance()
			p.advance()
			for !p.eof() && !strings.HasPrefix(p.src[p.pos:], "*/") {
				p.advance()
			}
			if p.eof() {
				return fmt.Errorf("%s:%d:%d: unterminated block comment", p.file, line, col)
			}
			p.advance()
			p.advance()
			continue
		}
		break
	}
	return nil
}

func (p *modParser) readIdent() string {
	start := p.pos
	for !p.eof() {
		r := rune(p.peek())
		if unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' || r == '-' {
			p.advance()
		} else {
			break
		}
	}
	return p.src[start:p.pos]
}

func (p *modParser) readQuotedString() (string, error) {
	if !p.consume('"') {
		return "", p.errf("expected quoted string")
	}
	var b strings.Builder
	for !p.eof() {
		ch := p.advance()
		if ch == '"' {
			return b.String(), nil
		}
		if ch == '\\' && !p.eof() {
			next := p.advance()
			b.WriteByte(next)
			continue
		}
		if ch == '\n' {
			return "", p.errf("unterminated string literal")
		}
		b.WriteByte(ch)
	}
	return "", p.errf("unterminated string literal")
}

func (p *modParser) errf(format string, args ...any) error {
	return fmt.Errorf("%s:%d:%d: %s", p.file, p.line, p.col, fmt.Sprintf(format, args...))
}
