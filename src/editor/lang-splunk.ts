// Language mode reused from CraftedSignal platform web/assets/js/cm.
import { StreamLanguage } from "@codemirror/language";

const commands = /^(search|where|eval|stats|chart|timechart|table|rename|fields|dedup|sort|head|tail|rex|transaction|append|appendcols|join|lookup|inputlookup|outputlookup|makeresults|map|streamstats|eventstats|bucket|bin|tstats|mstats|metadata|multisearch|union|collect|mcollect|sistats|sendemail|sitimechart|predict|xyseries|untable|contingency|associate|correlate|rare|top|anomalousvalue|anomalies|cluster|kmeans|outlier)\b/i;

const builtins = /\b(avg|count|dc|distinct_count|earliest|estdc|estdc_error|exactperc|latest|list|max|median|min|mode|perc|range|stdev|stdevp|sum|sumsq|var|values|first|last|rate|per_day|per_hour|per_minute|per_second|like|match|searchmatch|cidrmatch|case|coalesce|if|ifnull|isnull|isnotnull|mvcount|mvindex|mvfilter|mvjoin|mvappend|mvdedup|mvrange|mvsort|mvzip|typeof|len|lower|upper|ltrim|rtrim|trim|substr|replace|split|spath|printf|tostring|tonumber|tojson|fromjson|floor|ceil|round|abs|exp|ln|log|pow|sqrt|exact|now|relative_time|strftime|strptime|time|date_hour|date_mday|date_minute|date_month|date_second|date_wday|date_year|date_zone)\b/i;

const keywords = /\b(AS|BY|OVER|WHERE|AND|OR|NOT|IN|LIKE|CONTAINS|STARTS?WITH|ENDS?WITH|AS|BY|WITH|OVER|FROM|INTO|APPEND|USEOTHER|OUTPUTNEW|OUTPUT|OVERWRITE|CREATE|OUTPUT|SAVEDSEARCH|ADDTOTALS|AUTOREGRESS|BUCKET|DELTA|FILLNULL|MAKEMV|MULTIKV|NOMV|RENAME|REPLACE|REX|RETURN|REVERSE|SORT|SPATH|STRCAT|UNIQ|CONVERT|FILLDOWN)\b/i;

const operators = /[+\-*/%=<>!&]/;

export const splunkSPL = StreamLanguage.define({
    startState: function () {
        return { inBlockComment: false };
    },
    token: function (stream, state) {
        if (state.inBlockComment) {
            if (stream.match(/.*?\*\//)) {
                state.inBlockComment = false;
            } else {
                stream.skipToEnd();
            }
            return "comment";
        }
        if (stream.match(/\/\*/)) {
            if (!stream.match(/.*?\*\//)) {
                state.inBlockComment = true;
                stream.skipToEnd();
            }
            return "comment";
        }
        if (stream.match(/"(?:[^\\"]|\\.)*"/) || stream.match(/'(?:[^\\']|\\.)*'/)) {
            return "string";
        }
        if (stream.match(/`[^`]*`/)) {
            return "comment";
        }
        if (stream.match(commands)) {
            return "keyword";
        }
        if (stream.match(builtins)) {
            return "builtin";
        }
        if (stream.match(keywords)) {
            return "keyword";
        }
        if (stream.match(/_\w+/)) {
            return "variable-2";
        }
        if (stream.match(/\b\d+(\.\d+)?(e[+-]?\d+)?\b/i)) {
            return "number";
        }
        if (stream.match(operators)) {
            return "operator";
        }
        if (stream.match(/\|/)) {
            return "punctuation";
        }
        if (stream.match(/\[|\]/)) {
            return "bracket";
        }
        stream.next();
        return null;
    }
});
