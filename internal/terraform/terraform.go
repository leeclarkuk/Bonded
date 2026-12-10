// Package terraform reads the parts of Terraform configuration Bonded
// follows: providers and resources, with the values of their attributes
// where the configuration alone gives them. Variables take their defaults
// and any terraform.tfvars or *.auto.tfvars in the same directory, and
// locals are worked out from those. Anything that depends on state, a
// data source or another resource is unknown, and Bonded treats it so.
package terraform

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/zclconf/go-cty/cty"
	"github.com/zclconf/go-cty/cty/function"
	"github.com/zclconf/go-cty/cty/function/stdlib"
)

// Module is the configuration in one directory.
type Module struct {
	Dir       string
	Providers []*Block // provider blocks, with Name the provider and Alias set
	Resources []*Block
	ctx       *hcl.EvalContext
}

// Block is a provider or resource block, or a block nested in one.
type Block struct {
	Type   string // resource type, such as snowflake_stage; for a provider, its name
	Name   string // resource name; for a provider, its alias or ""
	Origin string // file:line
	body   *hclsyntax.Body
	ctx    *hcl.EvalContext
}

// Address is the resource's Terraform address.
func (b *Block) Address() string { return b.Type + "." + b.Name }

// Load reads the .tf and .tfvars files given, one module per directory.
func Load(files []string) ([]*Module, error) {
	byDir := map[string][]string{}
	for _, f := range files {
		byDir[filepath.Dir(f)] = append(byDir[filepath.Dir(f)], f)
	}
	dirs := make([]string, 0, len(byDir))
	for d := range byDir {
		dirs = append(dirs, d)
	}
	sort.Strings(dirs)
	var out []*Module
	for _, d := range dirs {
		m, err := loadModule(d, byDir[d])
		if err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, nil
}

func parse(path string) (*hclsyntax.Body, error) {
	src, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	f, diags := hclsyntax.ParseConfig(src, path, hcl.InitialPos)
	if diags.HasErrors() {
		return nil, fmt.Errorf("%s", diags.Error())
	}
	return f.Body.(*hclsyntax.Body), nil
}

func loadModule(dir string, files []string) (*Module, error) {
	sort.Strings(files)
	m := &Module{Dir: dir}
	vars := map[string]cty.Value{}
	var tfvars []string
	var bodies []*hclsyntax.Body
	for _, f := range files {
		if strings.HasSuffix(f, ".tfvars") {
			base := filepath.Base(f)
			if base == "terraform.tfvars" || strings.HasSuffix(base, ".auto.tfvars") {
				tfvars = append(tfvars, f)
			}
			continue
		}
		b, err := parse(f)
		if err != nil {
			return nil, err
		}
		bodies = append(bodies, b)
	}
	// Variables: their defaults, then tfvars files, terraform.tfvars first.
	for _, b := range bodies {
		for _, blk := range b.Blocks {
			if blk.Type != "variable" || len(blk.Labels) != 1 {
				continue
			}
			vars[blk.Labels[0]] = cty.DynamicVal
			if a, ok := blk.Body.Attributes["default"]; ok {
				if v, diags := a.Expr.Value(nil); !diags.HasErrors() {
					vars[blk.Labels[0]] = v
				}
			}
		}
	}
	sort.SliceStable(tfvars, func(i, j int) bool {
		return filepath.Base(tfvars[i]) == "terraform.tfvars" && filepath.Base(tfvars[j]) != "terraform.tfvars"
	})
	for _, f := range tfvars {
		b, err := parse(f)
		if err != nil {
			return nil, err
		}
		for name, a := range b.Attributes {
			if v, diags := a.Expr.Value(nil); !diags.HasErrors() {
				vars[name] = v
			}
		}
	}
	m.ctx = &hcl.EvalContext{
		Variables: map[string]cty.Value{"var": cty.ObjectVal(vars), "local": cty.EmptyObjectVal},
		Functions: functions,
	}
	// Locals can name each other, so work them out until nothing changes.
	locals := map[string]hcl.Expression{}
	for _, b := range bodies {
		for _, blk := range b.Blocks {
			if blk.Type == "locals" {
				for name, a := range blk.Body.Attributes {
					locals[name] = a.Expr
				}
			}
		}
	}
	vals := map[string]cty.Value{}
	for name := range locals {
		vals[name] = cty.DynamicVal
	}
	for range len(locals) + 1 {
		m.ctx.Variables["local"] = cty.ObjectVal(vals)
		next := map[string]cty.Value{}
		for name, e := range locals {
			next[name] = eval(e, m.ctx)
		}
		vals = next
	}
	m.ctx.Variables["local"] = cty.ObjectVal(vals)

	for _, b := range bodies {
		for _, blk := range b.Blocks {
			origin := fmt.Sprintf("%s:%d", blk.DefRange().Filename, blk.DefRange().Start.Line)
			switch {
			case blk.Type == "provider" && len(blk.Labels) == 1:
				p := &Block{Type: blk.Labels[0], Origin: origin, body: blk.Body, ctx: m.ctx}
				p.Name, _ = p.Str("alias")
				m.Providers = append(m.Providers, p)
			case blk.Type == "resource" && len(blk.Labels) == 2:
				m.Resources = append(m.Resources, &Block{Type: blk.Labels[0], Name: blk.Labels[1], Origin: origin, body: blk.Body, ctx: m.ctx})
			}
		}
	}
	return m, nil
}

var functions = map[string]function.Function{
	"lower": stdlib.LowerFunc, "upper": stdlib.UpperFunc, "format": stdlib.FormatFunc,
	"join": stdlib.JoinFunc, "split": stdlib.SplitFunc, "replace": stdlib.ReplaceFunc,
	"concat": stdlib.ConcatFunc, "trimspace": stdlib.TrimSpaceFunc, "tolist": stdlib.MakeToFunc(cty.List(cty.DynamicPseudoType)),
	"toset": stdlib.MakeToFunc(cty.Set(cty.DynamicPseudoType)), "tostring": stdlib.MakeToFunc(cty.String),
	"lookup": stdlib.LookupFunc, "merge": stdlib.MergeFunc, "distinct": stdlib.DistinctFunc,
}

// roots are the names an expression may use and still have a value.
var roots = map[string]bool{"var": true, "local": true}

// eval returns an expression's value, or an unknown value if it names
// anything outside the configuration: a resource, a data source, a
// module, or a function Bonded doesn't run.
func eval(e hcl.Expression, ctx *hcl.EvalContext) cty.Value {
	for _, t := range e.Variables() {
		if _, ok := ctx.Variables[t.RootName()]; !ok && !roots[t.RootName()] {
			return cty.DynamicVal
		}
	}
	v, diags := e.Value(ctx)
	if diags.HasErrors() {
		return cty.DynamicVal
	}
	return v
}

func (b *Block) value(name string) (cty.Value, bool) {
	a, ok := b.body.Attributes[name]
	if !ok {
		return cty.NilVal, false
	}
	return eval(a.Expr, b.ctx), true
}

// Has reports whether the block sets an attribute.
func (b *Block) Has(name string) bool {
	_, ok := b.body.Attributes[name]
	return ok
}

// Str returns a string attribute, and whether it is set and known.
func (b *Block) Str(name string) (string, bool) {
	v, ok := b.value(name)
	if !ok || !v.IsWhollyKnown() || v.IsNull() {
		return "", false
	}
	if v.Type() == cty.Bool {
		return fmt.Sprint(v.True()), true
	}
	if v.Type() != cty.String {
		return "", false
	}
	return v.AsString(), true
}

// Prefix returns the known start of a string attribute, and whether that
// is the whole string. "org.acct.${snowflake_database.x.name}" gives
// "org.acct.".
func (b *Block) Prefix(name string) (string, bool) {
	a, ok := b.body.Attributes[name]
	if !ok {
		return "", false
	}
	tpl, ok := a.Expr.(*hclsyntax.TemplateExpr)
	if !ok {
		s, ok := b.Str(name)
		return s, ok
	}
	var sb strings.Builder
	for _, p := range tpl.Parts {
		v := eval(p, b.ctx)
		if !v.IsWhollyKnown() || v.IsNull() || v.Type() != cty.String {
			return sb.String(), false
		}
		sb.WriteString(v.AsString())
	}
	return sb.String(), true
}

// Strs returns a list or set of strings. Elements that aren't known are
// left out, and the bool is false when any was, or the attribute is
// unknown.
func (b *Block) Strs(name string) ([]string, bool) {
	a, ok := b.body.Attributes[name]
	if !ok {
		return nil, true
	}
	var vals []cty.Value
	if tc, ok := a.Expr.(*hclsyntax.TupleConsExpr); ok {
		for _, e := range tc.Exprs {
			vals = append(vals, eval(e, b.ctx))
		}
	} else {
		v := eval(a.Expr, b.ctx)
		if !v.IsWhollyKnown() || v.IsNull() || !v.CanIterateElements() {
			return nil, false
		}
		for it := v.ElementIterator(); it.Next(); {
			_, ev := it.Element()
			vals = append(vals, ev)
		}
	}
	var out []string
	complete := true
	for _, v := range vals {
		if !v.IsWhollyKnown() || v.IsNull() || v.Type() != cty.String {
			complete = false
			continue
		}
		out = append(out, v.AsString())
	}
	return out, complete
}

// Ref returns a reference attribute, such as provider = snowflake.dr, as
// written.
func (b *Block) Ref(name string) string {
	a, ok := b.body.Attributes[name]
	if !ok {
		return ""
	}
	t, diags := hcl.AbsTraversalForExpr(a.Expr)
	if diags.HasErrors() {
		return ""
	}
	parts := []string{t.RootName()}
	for _, s := range t[1:] {
		if at, ok := s.(hcl.TraverseAttr); ok {
			parts = append(parts, at.Name)
		}
	}
	return strings.Join(parts, ".")
}

// Blocks returns the nested blocks of a type, with dynamic blocks
// expanded where their for_each is known. The bool is false when a
// dynamic block's for_each isn't, so there may be blocks Bonded can't see.
func (b *Block) Blocks(typ string) ([]*Block, bool) {
	var out []*Block
	complete := true
	for _, nb := range b.body.Blocks {
		origin := fmt.Sprintf("%s:%d", nb.DefRange().Filename, nb.DefRange().Start.Line)
		if nb.Type == typ {
			out = append(out, &Block{Type: typ, Origin: origin, body: nb.Body, ctx: b.ctx})
			continue
		}
		if nb.Type != "dynamic" || len(nb.Labels) != 1 || nb.Labels[0] != typ {
			continue
		}
		iter := typ
		if a, ok := nb.Body.Attributes["iterator"]; ok {
			if t := hcl.ExprAsKeyword(a.Expr); t != "" {
				iter = t
			}
		}
		var content *hclsyntax.Body
		for _, c := range nb.Body.Blocks {
			if c.Type == "content" {
				content = c.Body
			}
		}
		fe, ok := nb.Body.Attributes["for_each"]
		if !ok || content == nil {
			continue
		}
		v := eval(fe.Expr, b.ctx)
		if !v.IsWhollyKnown() || v.IsNull() || !v.CanIterateElements() {
			complete = false
			continue
		}
		for it := v.ElementIterator(); it.Next(); {
			k, ev := it.Element()
			vars := map[string]cty.Value{}
			for n, rv := range b.ctx.Variables {
				vars[n] = rv
			}
			vars[iter] = cty.ObjectVal(map[string]cty.Value{"key": k, "value": ev})
			out = append(out, &Block{Type: typ, Origin: origin, body: content, ctx: &hcl.EvalContext{Variables: vars, Functions: b.ctx.Functions}})
		}
	}
	return out, complete
}
