package scope

import (
	"cmp"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// Use the same decimal syntax as a JSON number. strconv.ParseFloat also
// accepts hex literals and separators that have no representation in JSON.
var decimal = regexp.MustCompile(`^-?(0|[1-9][0-9]*)(\.[0-9]+)?([Ee][+-]?[0-9]+)?$`)

func validType(kind string) bool {
	switch kind {
	case "string", "enum", "integer", "number", "boolean", "timestamp":
		return true
	}
	return false
}

func comparable(kind, op string) bool {
	switch op {
	case "eq", "ne":
		return true
	case "gt", "gte", "lt", "lte":
		return kind != "boolean" && kind != "enum"
	}
	return false
}

// Normalize checks scalar arity and exact representations, and canonicalizes
// sets without mutating the caller's slice.
func Normalize(v Value) (Value, error) {
	if !validType(v.Type) || len(v.Values) > 256 || !v.Many && len(v.Values) != 1 {
		return Value{}, ErrInvalid
	}
	out := Value{Type: v.Type, Many: v.Many, Values: make([]string, len(v.Values))}
	for i, s := range v.Values {
		if len(s) > 65536 || strings.IndexByte(s, 0) >= 0 || !utf8.ValidString(s) {
			return Value{}, ErrInvalid
		}
		switch v.Type {
		case "integer":
			n, err := strconv.ParseInt(s, 10, 64)
			if err != nil || strconv.FormatInt(n, 10) != s {
				return Value{}, ErrInvalid
			}
		case "boolean":
			if s != "true" && s != "false" {
				return Value{}, ErrInvalid
			}
		case "number":
			n, err := strconv.ParseFloat(s, 64)
			if err != nil || math.IsNaN(n) || math.IsInf(n, 0) || !decimal.MatchString(s) {
				return Value{}, ErrInvalid
			}
			if n == 0 {
				s = "0"
			} else {
				s = strconv.FormatFloat(n, 'g', -1, 64)
			}
		case "timestamp":
			if _, err := time.Parse("2006-01-02T15:04:05Z", s); err != nil || len(s) != 20 {
				return Value{}, ErrInvalid
			}
		}
		out.Values[i] = s
	}
	slices.Sort(out.Values)
	out.Values = slices.Compact(out.Values)
	return out, nil
}

func (f Field) accept(v Value) (Value, error) {
	if f.Type != v.Type || f.Many != v.Many || f.NonEmpty && (len(v.Values) == 0 || slices.Contains(v.Values, "")) {
		return Value{}, ErrMissing
	}
	return Normalize(v)
}

func scalar(kind, s string) any {
	switch kind {
	case "integer":
		n, _ := strconv.ParseInt(s, 10, 64)
		return n
	case "number":
		n, _ := strconv.ParseFloat(s, 64)
		return n
	case "boolean":
		return s == "true"
	}
	return s
}

func (v Value) native() any {
	if !v.Many {
		return scalar(v.Type, v.Values[0])
	}
	values := make([]any, len(v.Values))
	for i, s := range v.Values {
		values[i] = scalar(v.Type, s)
	}
	return values
}

func (o *Operand) resolve(all Facts) Value {
	if o.Constant != nil {
		return *o.Constant
	}
	return all[o.Key]
}

// All operands have already been type-checked and all facts resolved.
func (e *Expr) match(all Facts) bool {
	if e == nil {
		return true
	}
	switch e.Op {
	case "and":
		for _, child := range e.Args {
			if !child.match(all) {
				return false
			}
		}
		return true
	case "or":
		for _, child := range e.Args {
			if child.match(all) {
				return true
			}
		}
		return false
	case "not":
		return !e.Args[0].match(all)
	}
	l, r := e.Left.resolve(all), e.Right.resolve(all)
	if e.Op == "contains" || e.Op == "intersects" {
		allRequired := e.Op == "contains"
		for _, v := range r.Values {
			if _, ok := slices.BinarySearch(l.Values, v); ok != allRequired {
				return !allRequired
			}
		}
		return allRequired
	}
	a, b := l.Values[0], r.Values[0]
	var order int
	switch l.Type {
	case "integer":
		order = cmp.Compare(scalar(l.Type, a).(int64), scalar(l.Type, b).(int64))
	case "number":
		order = cmp.Compare(scalar(l.Type, a).(float64), scalar(l.Type, b).(float64))
	default:
		order = strings.Compare(a, b)
	}
	switch e.Op {
	case "eq":
		return order == 0
	case "ne":
		return order != 0
	case "gt":
		return order > 0
	case "gte":
		return order >= 0
	case "lt":
		return order < 0
	case "lte":
		return order <= 0
	}
	return false
}

func (p *Plan) bind(row Facts) (Facts, error) {
	if p == nil || p.digest == "" {
		return nil, ErrInvalid
	}
	all := make(Facts, len(p.dependencies))
	for key := range p.dependencies {
		f := p.fields[key]
		if f.Column == "" {
			all[key] = p.facts[key]
			continue
		}
		v, err := f.accept(row[key])
		if err != nil {
			return nil, ErrMissing
		}
		all[key] = v
	}
	return all, nil
}

// Project returns only the visible fields of one authoritative row. It
// validates dependencies of every applicable rule before and/or/not run.
func (p *Plan) Project(row Facts) (Facts, bool, error) {
	visible, _, ok, err := p.ProjectDetails(row)
	return visible, ok, err
}

// ProjectDetails also reports forced masks, independently of a field's
// original text. It never returns a protected original alongside a mask.
func (p *Plan) ProjectDetails(row Facts) (Facts, []string, bool, error) {
	all, err := p.bind(row)
	if err != nil {
		return nil, nil, false, err
	}
	read, hide, mask := map[string]bool{}, map[string]bool{}, map[string]bool{}
	for _, rule := range p.rules {
		if !rule.When.match(all) {
			continue
		}
		if rule.Deny && rule.empty() {
			return nil, nil, false, nil
		}
		for _, k := range rule.Hide {
			hide[k] = true
		}
		for _, k := range rule.Read {
			if rule.Deny {
				hide[k] = true
			} else {
				read[k] = true
			}
		}
		for _, k := range rule.Mask {
			if rule.Deny {
				hide[k] = true
			} else {
				read[k], mask[k] = true, true
			}
		}
	}
	result := make(Facts)
	var masked []string
	for k := range read {
		if hide[k] {
			continue
		}
		v, ok := row[k]
		if !ok {
			continue
		}
		n, err := p.fields[k].accept(v)
		if err != nil {
			return nil, nil, false, ErrMissing
		}
		if mask[k] {
			masked = append(masked, k)
			n = Value{Type: "string", Values: []string{"***"}}
		}
		result[k] = n
	}
	slices.Sort(masked)
	return result, masked, len(result) > 0, nil
}

// Candidates is an exact pre-retrieval adapter. Only permitted projections
// can be handed to a ranker, accumulator, or model.
func (p *Plan) Candidates(rows []Facts) ([]Facts, error) {
	if p == nil || p.digest == "" {
		return nil, ErrInvalid
	}
	out := make([]Facts, 0)
	for _, row := range rows {
		visible, ok, err := p.Project(row)
		if err != nil {
			return nil, err
		}
		if ok {
			out = append(out, visible)
		}
	}
	return out, nil
}

// Recheck requires a freshly resolved plan and an authoritative current row.
// A stale cache entry cannot provide either input.
func (p *Plan) Recheck(digest string, current Facts) (Facts, bool, error) {
	if p == nil || digest == "" || p.digest != digest {
		return nil, false, ErrDenied
	}
	return p.Project(current)
}
