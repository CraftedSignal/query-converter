package spl

// The stages the SPL reader reads from commands of the search reference that
// have no earlier plan form. Each is written back as the command it came from.

import (
	"strings"

	"github.com/craftedsignal/query-converter/engine/emit"
	"github.com/craftedsignal/query-converter/engine/plan"
)

// optionText writes an option value: a number or a word as it is, other text quoted.
func optionText(s string) string {
	if intText.MatchString(s) || floatText.MatchString(s) {
		return s
	}
	return word(s)
}

func (p *printer) mapStage(x *plan.MapSearch) (string, *emit.Cannot) {
	text := "map search=" + quote(x.Search)
	if x.MaxSearches != "" {
		text += " maxsearches=" + x.MaxSearches
	}
	return text, nil
}

func (p *printer) anomalyDetection(x *plan.AnomalyDetection) (string, *emit.Cannot) {
	text := "anomalydetection"
	for _, name := range x.Fields {
		text += " " + column(name)
	}
	if x.Method != "" {
		text += " method=" + word(x.Method)
	}
	if x.Threshold != "" {
		text += " threshold=" + optionText(x.Threshold)
	}
	if x.Action != "" {
		text += " action=" + word(x.Action)
	}
	if len(x.By) > 0 {
		names := make([]string, len(x.By))
		for i, name := range x.By {
			names[i] = column(name)
		}
		text += " BY " + strings.Join(names, " ")
	}
	return text, nil
}

func (p *printer) transpose(x *plan.Transpose) (string, *emit.Cannot) {
	text := "transpose"
	if x.Limit != "" {
		text += " " + x.Limit
	}
	if x.ColumnName != "" {
		text += " column_name=" + column(x.ColumnName)
	}
	if x.HeaderField != "" {
		text += " header_field=" + column(x.HeaderField)
	}
	if x.IncludeEmpty != "" {
		text += " include_empty=" + word(x.IncludeEmpty)
	}
	return text, nil
}

func (p *printer) fillNull(x *plan.FillNull) (string, *emit.Cannot) {
	l, ok := x.Value.(*plan.Lit)
	if !ok {
		return "", emit.No(plan.NotMapped, "fillnull")
	}
	switch l.Kind {
	case plan.Int, plan.Float:
		if l.Text == "0" {
			return "fillnull", nil
		}
		return "fillnull value=" + l.Text, nil
	case plan.String:
		return "fillnull value=" + quote(l.Text), nil
	}
	return "", emit.No(plan.NotMapped, "fillnull")
}

func (p *printer) tstatsStage(x *plan.Tstats) (string, *emit.Cannot) {
	aggs, after, no := p.aggregates(&plan.Aggregate{Span: x.Span, Scope: plan.PerGroup, Aggs: x.Aggs})
	if no != nil {
		return "", no
	}
	text := "tstats"
	if x.SummariesOnly != "" {
		text += " summariesonly=" + word(x.SummariesOnly)
	}
	if x.AllowOldSummaries != "" {
		text += " allow_old_summaries=" + word(x.AllowOldSummaries)
	}
	if aggs != "" {
		text += " " + aggs
	}
	text += " from datamodel=" + x.Datamodel
	if x.Where != nil {
		t, ok := p.search(plan.Regroup(x.Where))
		if !ok {
			return "", emit.No(plan.NotMapped, "tstats")
		}
		text += " where " + t.text
	}
	if len(x.Keys) > 0 {
		names := make([]string, len(x.Keys))
		for i, k := range x.Keys {
			names[i] = column(k.Name)
		}
		text += " BY " + strings.Join(names, " ")
	}
	if len(after) > 0 {
		text = strings.Join(append([]string{text}, after...), p.br())
	}
	return text, nil
}

func (p *printer) topValues(x *plan.TopValues) (string, *emit.Cannot) {
	text := "top limit=" + x.N + " useother=t"
	if x.CountField != "" && x.CountField != "count" {
		text += " countfield=" + column(x.CountField)
	}
	if x.PercentField != "" && x.PercentField != "percent" {
		text += " percentfield=" + column(x.PercentField)
	}
	if !x.ShowCount {
		text += " showcount=f"
	}
	if !x.ShowPercent {
		text += " showperc=f"
	}
	if x.OtherStr != "" && x.OtherStr != "OTHER" {
		text += " otherstr=" + word(x.OtherStr)
	}
	for _, name := range x.Fields {
		text += " " + column(name)
	}
	if len(x.By) > 0 {
		names := make([]string, len(x.By))
		for i, name := range x.By {
			names[i] = column(name)
		}
		text += " by " + strings.Join(names, " ")
	}
	return text, nil
}

func (p *printer) makemv(x *plan.Makemv) (string, *emit.Cannot) {
	return "makemv tokenizer=" + quote(x.Tokenizer) + " " + column(x.Field), nil
}

func (p *printer) bucket(x *plan.Bucket) (string, *emit.Cannot) {
	return "bucket " + column(x.Field) + " bins=" + x.Bins, nil
}

func (p *printer) untable(x *plan.Untable) (string, *emit.Cannot) {
	return "untable " + column(x.Key) + " " + column(x.NameColumn) + " " + column(x.ValueColumn), nil
}

func (p *printer) cluster(x *plan.Cluster) (string, *emit.Cannot) {
	text := "cluster"
	if x.ShowCount {
		text += " showcount=t"
	}
	if x.CountField != "" && x.CountField != "cluster_count" {
		text += " countfield=" + column(x.CountField)
	}
	if x.LabelField != "" && x.LabelField != "cluster_label" {
		text += " labelfield=" + column(x.LabelField)
	}
	if x.Field != "" {
		text += " field=" + column(x.Field)
	}
	return text, nil
}

func (p *printer) trendline(x *plan.Trendline) (string, *emit.Cannot) {
	var parts []string
	for _, term := range x.Terms {
		part := term.Kind + term.Period + "(" + column(term.Field) + ")"
		if term.Name != "" {
			part += " AS " + column(term.Name)
		}
		parts = append(parts, part)
	}
	return "trendline " + strings.Join(parts, " "), nil
}

func (p *printer) mstats(x *plan.Mstats) (string, *emit.Cannot) {
	aggs, after, no := p.aggregates(&plan.Aggregate{Span: x.Span, Scope: plan.PerGroup, Aggs: x.Aggs})
	if no != nil {
		return "", no
	}
	text := "mstats " + aggs
	if x.Where != nil {
		t, ok := p.search(plan.Regroup(x.Where))
		if !ok {
			return "", emit.No(plan.NotMapped, "mstats")
		}
		text += " WHERE " + t.text
	}
	if len(x.Keys) > 0 {
		names := make([]string, len(x.Keys))
		for i, k := range x.Keys {
			names[i] = column(k.Name)
		}
		text += " BY " + strings.Join(names, " ")
	}
	if x.TimeSpan != "" {
		text += " span=" + x.TimeSpan
	}
	if len(after) > 0 {
		text = strings.Join(append([]string{text}, after...), p.br())
	}
	return text, nil
}

func (p *printer) foreach(x *plan.Foreach) (string, *emit.Cannot) {
	names := make([]string, len(x.Fields))
	for i, name := range x.Fields {
		names[i] = column(name)
	}
	return "foreach " + strings.Join(names, " ") + " [" + x.Body + "]", nil
}

func (p *printer) gentimes(x *plan.Gentimes) (string, *emit.Cannot) {
	text := "gentimes start=" + x.Start
	if x.End != "" {
		text += " end=" + x.End
	}
	if x.Increment != "" {
		text += " increment=" + x.Increment
	}
	return text, nil
}

func (p *printer) predict(x *plan.Predict) (string, *emit.Cannot) {
	names := make([]string, len(x.Fields))
	for i, name := range x.Fields {
		names[i] = column(name)
	}
	text := "predict " + strings.Join(names, " ")
	if x.FutureTimespan != "" {
		text += " future_timespan=" + optionText(x.FutureTimespan)
	}
	if x.Algorithm != "" {
		text += " algorithm=" + word(x.Algorithm)
	}
	if x.Holdback != "" {
		text += " holdback=" + optionText(x.Holdback)
	}
	return text, nil
}

func (p *printer) kmeans(x *plan.Kmeans) (string, *emit.Cannot) {
	text := "kmeans"
	if x.K != "" {
		text += " k=" + x.K
	}
	for _, name := range x.Fields {
		text += " " + column(name)
	}
	return text, nil
}

func (p *printer) xyseries(x *plan.Xyseries) (string, *emit.Cannot) {
	names := []string{column(x.XField), column(x.YNameField)}
	for _, name := range x.YDataFields {
		names = append(names, column(name))
	}
	return "xyseries " + strings.Join(names, " "), nil
}

func (p *printer) outputLookup(x *plan.OutputLookup) (string, *emit.Cannot) {
	return "outputlookup " + column(x.Filename), nil
}

func (p *printer) outputCSV(x *plan.OutputCSV) (string, *emit.Cannot) {
	return "outputcsv " + column(x.Filename), nil
}

func (p *printer) format(x *plan.Format) (string, *emit.Cannot) {
	text := "format"
	if x.MaxResults != "" {
		text += " maxresults=" + x.MaxResults
	}
	return text, nil
}
