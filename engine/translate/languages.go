package translate

import (
	"github.com/craftedsignal/query-converter/engine/lang/eql"
	"github.com/craftedsignal/query-converter/engine/lang/fql"
	"github.com/craftedsignal/query-converter/engine/lang/kql"
	"github.com/craftedsignal/query-converter/engine/lang/leql"
	"github.com/craftedsignal/query-converter/engine/lang/sigma"
	"github.com/craftedsignal/query-converter/engine/lang/spl"
	"github.com/craftedsignal/query-converter/engine/plan"
)

// languages is the table of supported languages.
var languages = map[string]Language{
	plan.KQL: {Read: kql.Read, Write: kql.Write, Frames: []Frame{{Before: "Source\n| where "}}},
	plan.SPL: {Read: spl.Read, Write: spl.Write, Frames: []Frame{
		{Before: "search index=YOUR_INDEX "},
		{Before: "search index=YOUR_INDEX\n| where "},
	}},
	plan.Sigma: {Read: sigma.Read, Write: sigma.Write},
	plan.EQL:   {Read: eql.Read, Write: eql.Write, Frames: []Frame{{Before: "any where "}}},
	plan.LEQL:  {Read: leql.Read, Write: leql.Write},
	plan.FQL:   {Read: fql.Read, Write: fql.Write},
}
