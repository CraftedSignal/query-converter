package kql

import (
	"strings"

	"github.com/craftedsignal/query-converter/engine/plan"
)

// eventTimeNames are the columns that hold the time of the event in Microsoft
// Sentinel and Defender XDR tables.
var eventTimeNames = []string{"TimeGenerated", "Timestamp"}

// eventTime reads the event-time columns as plan.EventTime, unless the query
// assigns the name itself.
func (r *reader) eventTime() {
	names := map[string]bool{}
	for _, name := range eventTimeNames {
		if !r.assigned[name] && r.lets[name] == nil && strings.Contains(r.q.Text, name) {
			names[name] = true
		}
	}
	if len(names) == 0 {
		return
	}
	read := func(e plan.Expr) plan.Expr {
		if f, ok := e.(*plan.Field); ok && names[f.Name] {
			return &plan.EventTime{Span: f.Span}
		}
		return e
	}
	for _, let := range r.q.Lets {
		let.Value = plan.Map(let.Value, read)
		if let.Table != nil {
			let.Table = plan.MapPipeline(let.Table, read)
			r.renames(let.Table)
		}
	}
	r.q.Root = plan.MapPipeline(r.q.Root, read)
	r.renames(r.q.Root)
}

// renames puts the column back where a rename names it as its source.
func (r *reader) renames(p *plan.Pipeline) {
	if p == nil {
		return
	}
	if p.Source != nil {
		for _, sub := range p.Source.Sub {
			r.renames(sub)
		}
	}
	for _, st := range p.Stages {
		if x, ok := st.(*plan.Project); ok && x.Mode == plan.Rename {
			for i, col := range x.Cols {
				if at, ok := col.From.(*plan.EventTime); ok {
					name := strings.Trim(r.q.Text[at.Start:at.End], `['"]`)
					x.Cols[i].From = &plan.Field{Span: at.Span, Name: name}
				}
			}
		}
		for _, sub := range plan.SubPipelines(st) {
			r.renames(sub)
		}
	}
}
