package converter

import (
 "encoding/json"
 "testing"
 spl "github.com/craftedsignal/spl-parser"
)

func TestSPLCommonRenameAssignedValues(t *testing.T) {
 const source = `search index=alpha | eval a=1 | union [search index=beta | eval a=2] | rename a AS b | table id b`
 const want = `Source_1 | extend a=1 | union (Source_2 | extend a=2) | project-away b | project-rename b=a | project id, b`
 data := map[string][]planRow{"alpha":{{"id":float64(7),"b":float64(9)},{"id":float64(7),"b":nil}},"beta":{{"id":float64(0),"b":"old"}}}
 rows := []planRow{{"id":float64(7),"b":float64(1)},{"id":float64(7),"b":float64(1)},{"id":float64(0),"b":float64(2)}}
 native:=spl.ExtractConditions(source)
 before,_:=json.Marshal(native)
 result:=Convert(Request{Source:"spl",Target:"kql",Query:source})
 evidence,_:=json.Marshal(map[string]any{"source":source,"native":native,"result":result,"expected_output":want,"expected_rows":rows})
 t.Logf("COMMON_VALUE_ORIGINAL %s",evidence)
 assertPlanRows(t,renameSyntaxBag(t,"spl",source,data),rows)
 if result.Status!="warning" || result.Output!=want {t.Fatalf("complete common value rename: %+v; want %q",result,want)}
 assertPlanRows(t,renameSyntaxBag(t,"kql",result.Output,map[string][]planRow{"Source_1":data["alpha"],"Source_2":data["beta"]}),rows)
 after,_:=json.Marshal(native);if string(before)!=string(after){t.Fatal("source model mutated")}
 same:=Convert(Request{Source:"spl",Target:"spl",Query:source});if same.Output!=source{t.Fatal("same-native source bytes changed")}
}
