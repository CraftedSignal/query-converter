package converter

import "strings"

// Kusto SyntaxFacts keywords which cannot be ordinary identifiers, plus
// literal spellings. Contextual identifier keywords (for example count) remain
// readable. Source: microsoft/Kusto-Query-Language Syntax/SyntaxFacts.cs.
var kqlReservedFields = func() map[string]bool {
	result := map[string]bool{}
	for _, word := range strings.Fields(`__contextual_datatable __crossCluster __crossDB __executeAndCache __id __isFuzzy __noWithSource __packedColumn __projectAway __sourceColumnIndex accumulate and anomalychart areachart as asc bagexpansion barchart between bin_legacy boolean by byte cachingpolicy callout cancel card char columnchart contains contains_cs containscs cycles dataexport datascope datatable date datetime decimal decodeblocks desc double dynamic earliest encodingpolicy endswith endswith_cs expandoutput extent_tags_retention external_data externaldata false find first flags float force_remote harddelete hardretention has has_all has_any has_cs hasprefix hasprefix_cs hassuffix hassuffix_cs hotcache in int int16 int32 int64 int8 invoke isfuzzy journal kind ladderchart last latest like likecs linechart long materialize mdm missing nooptimization notcontains notcontainscs notlike notlikecs null of or others pathformat piechart pivotchart print project queries query_results real relaxed restricted_view_access row_level_security rowstore rowstore_references rowstore_sealinfo rowstorepolicy rowstores sample scatterchart seal seals search set shards simple softdelete softretention sql stackedareachart startswith startswith_cs statistics storedqueryresultcontainers string tablepurge time timechart timeline timepivot timespan title to toscalar totable treemap true uint uint16 uint32 uint64 uint8 ulong union uniqueid unrestrictedviewers verbose viewers views where with_itemindex with_match_id with_source with_step_name withsource writeaheadlog`) {
		result[strings.ToLower(word)] = true
	}
	return result
}()

func simpleFieldToken(text, language string) (string, bool) {
	if fieldName.MatchString(text) {
		return text, true
	}
	x, ok := parseScalar(text, language)
	if !ok || x.kind != "field" || !fieldName.MatchString(x.text) {
		return "", false
	}
	return x.text, true
}

// A field called where/by/and is a completed SPL field-list argument, not
// a dangling Boolean operator. The authoritative native stage is still checked.
func completedSPLFieldList(query string) bool {
	last := strings.TrimSpace(query[strings.LastIndex(query, "|")+1:])
	words := strings.Fields(last)
	if len(words) < 2 {
		return false
	}
	switch words[0] {
	case "table", "fields":
		args := words[1:]
		if words[0] == "fields" && (args[0] == "-" || args[0] == "+") {
			args = args[1:]
		}
		if len(args) == 0 {
			return false
		}
		for _, word := range args {
			for _, part := range strings.Split(word, ",") {
				if _, ok := simpleFieldToken(part, "spl"); !ok {
					return false
				}
			}
		}
		return true
	case "sort":
		args := strings.TrimSpace(strings.TrimPrefix(last, "sort"))
		if strings.Trim(words[1], "0123456789") == "" || strings.HasPrefix(words[1], "limit=") {
			args = strings.TrimSpace(strings.TrimPrefix(args, words[1]))
		}
		_, ok := parseSPLSort(args)
		return ok
	}
	return false
}
