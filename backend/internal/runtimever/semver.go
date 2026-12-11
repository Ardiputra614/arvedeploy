package runtimever

import (
	"errors"
	"strconv"
	"strings"
)

// Version is a release version without pre-release or build parts.
type Version [3]int

func (v Version) String() string {
	return strconv.Itoa(v[0]) + "." + strconv.Itoa(v[1]) + "." + strconv.Itoa(v[2])
}

// Compare returns -1, 0 or 1.
func (v Version) Compare(o Version) int {
	for i := 0; i < 3; i++ {
		switch {
		case v[i] < o[i]:
			return -1
		case v[i] > o[i]:
			return 1
		}
	}
	return 0
}

// partial is a version that may stop after the major or minor part
// ("18", "18.2") or use a wildcard ("18.x", "*"). parts counts the numbers
// given: 0 for a bare wildcard.
type partial struct {
	v     Version
	parts int
}

var errBadVersion = errors.New("invalid version")

// parsePartial reads "18", "v18.2", "18.x", "18.2.3", "*". Pre-release and
// build suffixes ("-rc.1", "+abc") are dropped.
func parsePartial(s string) (partial, error) {
	s = strings.TrimSpace(s)
	s = strings.TrimPrefix(strings.TrimPrefix(s, "v"), "=")
	if i := strings.IndexAny(s, "-+"); i > 0 {
		s = s[:i]
	}
	if s == "" || s == "*" || s == "x" || s == "X" {
		return partial{}, nil
	}
	fields := strings.Split(s, ".")
	if len(fields) > 3 {
		return partial{}, errBadVersion
	}
	var p partial
	for i, f := range fields {
		if f == "x" || f == "X" || f == "*" {
			break
		}
		n, err := strconv.Atoi(f)
		if err != nil || n < 0 || n > 9999 {
			return partial{}, errBadVersion
		}
		p.v[i] = n
		p.parts = i + 1
	}
	return p, nil
}

// bound is one comparison: v op version.
type bound struct {
	op string // ">=", ">", "<", "<="
	v  Version
}

func (b bound) ok(v Version) bool {
	c := v.Compare(b.v)
	switch b.op {
	case ">=":
		return c >= 0
	case ">":
		return c > 0
	case "<":
		return c < 0
	case "<=":
		return c <= 0
	}
	return false
}

// next returns the first version above every version matching p.
func (p partial) next() Version {
	switch p.parts {
	case 1:
		return Version{p.v[0] + 1, 0, 0}
	case 2:
		return Version{p.v[0], p.v[1] + 1, 0}
	}
	return Version{p.v[0], p.v[1], p.v[2] + 1}
}

// comparator turns one npm comparator ("^18.2", ">=16", "~1.2.3", "18.x")
// into bounds.
func comparator(s string) ([]bound, error) {
	op := ""
	for _, o := range []string{">=", "<=", "~>", ">", "<", "^", "~", "="} {
		if strings.HasPrefix(s, o) {
			op, s = o, strings.TrimSpace(s[len(o):])
			break
		}
	}
	p, err := parsePartial(s)
	if err != nil {
		return nil, err
	}
	if p.parts == 0 {
		switch op {
		case "<", ">":
			return []bound{{"<", Version{}}}, nil // matches nothing
		}
		return nil, nil // any version
	}
	switch op {
	case ">=":
		return []bound{{">=", p.v}}, nil
	case ">":
		if p.parts == 3 {
			return []bound{{">", p.v}}, nil
		}
		return []bound{{">=", p.next()}}, nil
	case "<":
		return []bound{{"<", p.v}}, nil
	case "<=":
		if p.parts == 3 {
			return []bound{{"<=", p.v}}, nil
		}
		return []bound{{"<", p.next()}}, nil
	case "^":
		upper := Version{p.v[0] + 1, 0, 0}
		if p.v[0] == 0 {
			switch {
			case p.parts == 1:
				upper = Version{1, 0, 0}
			case p.v[1] > 0 || p.parts == 2:
				upper = Version{0, p.v[1] + 1, 0}
			default:
				upper = Version{0, 0, p.v[2] + 1}
			}
		}
		return []bound{{">=", p.v}, {"<", upper}}, nil
	case "~", "~>":
		if p.parts == 1 {
			return []bound{{">=", p.v}, {"<", Version{p.v[0] + 1, 0, 0}}}, nil
		}
		return []bound{{">=", p.v}, {"<", Version{p.v[0], p.v[1] + 1, 0}}}, nil
	}
	// "=" or no operator: an X-range.
	if p.parts == 3 {
		return []bound{{">=", p.v}, {"<=", p.v}}, nil
	}
	return []bound{{">=", p.v}, {"<", p.next()}}, nil
}

// Range is a parsed npm-style version range such as package.json's
// engines.node: "||" alternatives of space-separated comparators, with
// hyphen ranges ("16 - 18").
type Range struct {
	sets [][]bound
}

// ParseRange parses an npm version range.
func ParseRange(s string) (Range, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return Range{}, errBadVersion
	}
	var r Range
	for _, alt := range strings.Split(s, "||") {
		alt = strings.TrimSpace(alt)
		var set []bound
		if lo, hi, ok := strings.Cut(alt, " - "); ok {
			a, err := parsePartial(lo)
			if err != nil {
				return Range{}, err
			}
			b, err := parsePartial(hi)
			if err != nil {
				return Range{}, err
			}
			set = append(set, bound{">=", a.v})
			if b.parts == 3 {
				set = append(set, bound{"<=", b.v})
			} else if b.parts > 0 {
				set = append(set, bound{"<", b.next()})
			}
		} else {
			// "> = 18" style spacing: glue an operator to its version.
			tokens := strings.Fields(alt)
			for i := 0; i < len(tokens); i++ {
				tok := tokens[i]
				if strings.Trim(tok, "<>=^~") == "" && i+1 < len(tokens) {
					tok += tokens[i+1]
					i++
				}
				bs, err := comparator(tok)
				if err != nil {
					return Range{}, err
				}
				set = append(set, bs...)
			}
		}
		r.sets = append(r.sets, set)
	}
	return r, nil
}

// Contains reports whether v is in the range.
func (r Range) Contains(v Version) bool {
	for _, set := range r.sets {
		ok := true
		for _, b := range set {
			if !b.ok(v) {
				ok = false
				break
			}
		}
		if ok {
			return true
		}
	}
	return false
}
