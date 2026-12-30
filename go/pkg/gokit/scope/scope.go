// Package scope compiles typed access policies. The caller resolves
// the resource, action, version and facts from authoritative sources before
// compiling. End users may supply Query values, never Schema or Rule values.
package scope

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"

	jsoniter "github.com/json-iterator/go"
)

var (
	ErrDenied      = errors.New("data access denied")
	ErrInvalid     = errors.New("invalid scope")
	ErrMissing     = errors.New("missing or invalid required fact")
	ErrUnsupported = errors.New("unsupported execution capability")
)

// Capabilities lists the operations this executor can enforce. Deployments
// compare this with their generated data requirements before accepting calls.
func Capabilities() []string {
	return []string{"aggregate", "count", "create", "delete", "export", "fields", "filter", "mask", "rows", "sort", "update"}
}

// Many distinguishes an explicitly typed empty set from a missing fact. Values
// are the canonical text forms of the declared type, not arbitrary JSON.
type Value struct {
	Type   string   `json:"type"`
	Many   bool     `json:"many"`
	Values []string `json:"values"`
}

type Operand struct {
	Key      string `json:"key,omitempty"`
	Constant *Value `json:"constant,omitempty"`
}

type Expr struct {
	Op    string   `json:"op"`
	Args  []*Expr  `json:"args,omitempty"`
	Left  *Operand `json:"left,omitempty"`
	Right *Operand `json:"right,omitempty"`
}

// An allow grants only the named operations on matching rows. Mask grants
// a fixed, fully redacted representation. Hide takes precedence over Mask.
// A deny with no named operations removes the entire matching row.
type Rule struct {
	Deny      bool     `json:"deny"`
	When      *Expr    `json:"when,omitempty"`
	Read      []string `json:"read,omitempty"`
	Hide      []string `json:"hide,omitempty"`
	Mask      []string `json:"mask,omitempty"`
	Filter    []string `json:"filter,omitempty"`
	Sort      []string `json:"sort,omitempty"`
	Create    []string `json:"create,omitempty"`
	Update    []string `json:"update,omitempty"`
	Delete    bool     `json:"delete,omitempty"`
	Export    []string `json:"export,omitempty"`
	Aggregate []string `json:"aggregate,omitempty"`
}

// A blank Column is a context fact. A nonblank Column is the single trusted
// physical name of the row field. Context facts are never projected.
type Field struct {
	Type     string `json:"type"`
	Column   string `json:"column,omitempty"`
	Many     bool   `json:"many"`
	NonEmpty bool   `json:"nonEmpty"`
}
type Schema map[string]Field
type Facts map[string]Value

type Filter struct {
	Key, Op string
	Value   Value
}
type Order struct {
	Key  string
	Desc bool
}

// Query accepts exact schema keys only. The adapter supplies IDKey from
// its validated primary key. A nil IDs slice lists rows, an empty, non-nil
// slice selects none. Filters are scalar comparisons combined with AND.
type Query struct {
	IDKey         string
	IDs           []string
	Fields        []string
	Filters       []Filter
	Order         []Order
	Limit, Offset int
	Export        bool
	// RequireClear protects identifiers used as keys in a subsequent relation.
	RequireClear []string
}
type Result struct {
	Rows  []map[string]any
	Total int64
}

var (
	identifier = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,127}$`)
	keyPattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_.-]{0,190}$`)
)

// Plan owns an immutable snapshot. Version is the release identifier supplied
// by the application. Digest also binds the schema, normalized rules and facts.
type Plan struct {
	version, digest string
	fields          Schema
	facts           Facts
	rules           []Rule
	dependencies    map[string]bool
	columns         []string
}

func (p *Plan) Version() string { return p.version }
func (p *Plan) Digest() string  { return p.digest }
func (p *Plan) Fields() Schema  { return maps.Clone(p.fields) }

func Validate(schema Schema, rules []Rule) error {
	_, err := validate(schema, rules)
	return err
}

func Compile(version string, schema Schema, facts Facts, rules []Rule) (*Plan, error) {
	if strings.TrimSpace(version) == "" || len(version) > 512 {
		return nil, ErrInvalid
	}
	p, err := validate(schema, rules)
	if err != nil {
		return nil, err
	}
	p.version = version
	p.facts = make(Facts)
	for key := range p.dependencies {
		f := schema[key]
		if f.Column != "" {
			continue
		}
		v, ok := facts[key]
		if !ok {
			return nil, ErrMissing
		}
		n, err := f.accept(v)
		if err != nil {
			return nil, ErrMissing
		}
		p.facts[key] = n
	}
	// Only used context facts are included. The caller's version must include
	// identity, assignment, policy, source and deployment revision information.
	b, err := jsoniter.ConfigCompatibleWithStandardLibrary.Marshal([]any{version, p.fields, p.facts, p.rules})
	if err != nil {
		return nil, ErrInvalid
	}
	p.digest = fmt.Sprintf("%x", sha256.Sum256(b))
	return p, nil
}

func validate(schema Schema, rules []Rule) (*Plan, error) {
	if len(schema) == 0 || len(schema) > 256 || len(rules) == 0 || len(rules) > 128 {
		return nil, ErrInvalid
	}
	p := &Plan{fields: maps.Clone(schema), dependencies: make(map[string]bool)}
	seen := make(map[string]bool)
	for key, f := range schema {
		if !keyPattern.MatchString(key) || !validType(f.Type) {
			return nil, ErrInvalid
		}
		if f.Column != "" {
			lower := strings.ToLower(f.Column)
			if !identifier.MatchString(f.Column) || seen[lower] {
				return nil, ErrInvalid
			}
			seen[lower] = true
			p.columns = append(p.columns, key)
		}
	}
	slices.Sort(p.columns)
	budget := 512
	for _, r := range rules {
		if r.When != nil {
			tree, err := p.expression(r.When, 0, &budget)
			if err != nil {
				return nil, err
			}
			r.When = tree
		}
		for _, list := range []*[]string{&r.Read, &r.Hide, &r.Mask, &r.Filter, &r.Sort, &r.Create, &r.Update, &r.Export, &r.Aggregate} {
			if len(*list) > len(p.columns) {
				return nil, ErrInvalid
			}
			for _, k := range *list {
				f := p.fields[k]
				if f.Column == "" {
					return nil, ErrInvalid
				}
				if (list == &r.Filter || list == &r.Sort || list == &r.Aggregate) && f.Many {
					return nil, ErrUnsupported
				}
			}
			*list = slices.Clone(*list)
			slices.Sort(*list)
			*list = slices.Compact(*list)
		}
		if !r.Deny && r.empty() {
			return nil, ErrInvalid
		}
		p.rules = append(p.rules, r)
	}
	return p, nil
}

func (r Rule) empty() bool {
	return !r.Delete && len(r.Read)+len(r.Mask)+len(r.Hide)+len(r.Filter)+len(r.Sort)+len(r.Create)+len(r.Update)+len(r.Export)+len(r.Aggregate) == 0
}

// expression validates the entire tree before evaluation. This includes
// short-circuited branches and guards depth and total size before cloning.
func (p *Plan) expression(e *Expr, depth int, budget *int) (*Expr, error) {
	if e == nil || depth >= 16 || *budget <= 0 {
		return nil, ErrInvalid
	}
	*budget--
	out := &Expr{Op: e.Op}
	if e.Op == "and" || e.Op == "or" || e.Op == "not" {
		if e.Left != nil || e.Right != nil || len(e.Args) > 64 || (e.Op == "not" && len(e.Args) != 1) || (e.Op != "not" && len(e.Args) < 2) {
			return nil, ErrInvalid
		}
		for _, child := range e.Args {
			a, err := p.expression(child, depth+1, budget)
			if err != nil {
				return nil, err
			}
			out.Args = append(out.Args, a)
		}
		return out, nil
	}
	if len(e.Args) != 0 {
		return nil, ErrInvalid
	}
	l, lt, err := p.operand(e.Left)
	if err != nil {
		return nil, err
	}
	r, rt, err := p.operand(e.Right)
	if err != nil {
		return nil, err
	}
	if lt.Type != rt.Type {
		return nil, ErrInvalid
	}
	switch e.Op {
	case "contains":
		if !lt.Many {
			return nil, ErrInvalid
		}
	case "intersects":
		if !lt.Many || !rt.Many {
			return nil, ErrInvalid
		}
	case "eq", "ne", "gt", "gte", "lt", "lte":
		if lt.Many || rt.Many || !comparable(lt.Type, e.Op) {
			return nil, ErrInvalid
		}
	default:
		return nil, ErrInvalid
	}
	out.Left, out.Right = l, r
	return out, nil
}

func (p *Plan) operand(o *Operand) (*Operand, Field, error) {
	if o == nil || (o.Key == "") == (o.Constant == nil) {
		return nil, Field{}, ErrInvalid
	}
	if o.Key != "" {
		f, ok := p.fields[o.Key]
		if !ok {
			return nil, Field{}, ErrInvalid
		}
		p.dependencies[o.Key] = true
		return &Operand{Key: o.Key}, f, nil
	}
	n, err := Normalize(*o.Constant)
	if err != nil {
		return nil, Field{}, err
	}
	return &Operand{Constant: &n}, Field{Type: n.Type, Many: n.Many}, nil
}
