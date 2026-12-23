package spl

import (
	"strings"

	"github.com/craftedsignal/query-converter/engine/plan"
)

// ctimeFormat is the format of the security_content_ctime macro.
const ctimeFormat = "%Y-%m-%dT%H:%M:%S"

func macroName(body string) string {
	name, _, _ := strings.Cut(body, "(")
	return strings.TrimSpace(name)
}

func macroArg(body string) string {
	_, rest, ok := strings.Cut(body, "(")
	if !ok {
		return ""
	}
	arg := strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(rest), ")"))
	if len(arg) >= 2 && arg[0] == '"' && arg[len(arg)-1] == '"' {
		arg = evalString(arg[1 : len(arg)-1])
	}
	return arg
}

func summariesMacro(name string) bool {
	return name == "summariesonly" || name == "security_content_summariesonly"
}

func macroExpr(t token, name string) plan.Expr {
	return &plan.OpaqueExpr{Span: plan.Span{Start: t.start, End: t.end}, Lang: plan.SPL, Text: t.text, Reason: plan.External, What: "macro:" + name}
}

func (r *reader) assume(span plan.Span, message string) {
	r.q.Notes = append(r.q.Notes, plan.Note{Code: "assumed-definition", Message: message, Span: span})
}

// macroStep reads a step that is one macro.
func (c *command) macroStep(t token) {
	name, arg := macroName(t.inner()), macroArg(t.inner())
	switch {
	case strings.HasPrefix(name, "comment:") || strings.HasPrefix(name, "#"):
		// Text between backticks that says what it is.
		c.keep(plan.Comment, "")
	case (name == "security_content_ctime" || name == "ctime") && arg != "" && !strings.ContainsAny(arg, "*,"):
		c.r.assume(c.span, "The macro "+name+" is read by its published definition.")
		value := call(plan.FnFormatTime, "ctime", c.span, &plan.Field{Span: c.span, Name: arg}, &plan.Lit{Span: c.span, Kind: plan.String, Text: ctimeFormat})
		c.add(&plan.Extend{Span: c.span, Sets: []plan.Assign{{Span: c.span, Name: arg, Value: value}}})
	case name == "drop_dm_object_name" && arg != "" && !strings.ContainsAny(arg, "*,"):
		c.r.assume(c.span, "The macro drop_dm_object_name is read by its published definition.")
		c.add(&plan.Project{Span: c.span, Mode: plan.Rename, Cols: []plan.Col{{Span: c.span, Name: "*", Glob: true, From: &plan.Field{Span: c.span, Name: arg + ".*"}}}})
	case strings.HasSuffix(name, "_filter"):
		c.keep(plan.NoEffect, "macro:"+name)
	default:
		c.keep(plan.External, "macro:"+name)
	}
}
