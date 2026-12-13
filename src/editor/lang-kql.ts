// Language mode reused from CraftedSignal platform web/assets/js/cm.
import { StreamLanguage } from "@codemirror/language";

const commands = /^(where|extend|project|summarize|join|union|take|limit|top|sort|order|distinct|count|sample|mv-expand|mv-apply|parse|evaluate|invoke|render|make-series|as|let|set|print|range|datatable)\b/i;

const builtins = /\b(ago|now|datetime|timespan|totimespan|todatetime|startofday|startofweek|startofmonth|startofyear|endofday|endofweek|endofmonth|endofyear|dayofweek|dayofmonth|dayofyear|weekofyear|monthofyear|getyear|getmonth|abs|acos|asin|atan|atan2|beta_cdf|beta_inv|beta_pdf|ceiling|cos|cosh|degrees|exp|exp10|exp2|floor|gamma|isfinite|isinf|isnan|log|log10|log2|pi|pow|radians|rand|round|sign|sin|sinh|sqrt|tan|tanh|array_concat|array_length|array_slice|array_split|pack_array|bag_keys|bag_merge|bag_remove_keys|jaccard_index|pack|pack_all|pack_dictionary|zip|dynamic_to_json|parse_json|parse_xml|parse_csv|parse_ipv4|parse_ipv6|parse_url|parse_urlquery|parse_version|extract|extract_all|extractjson|base64_encode_tostring|base64_decode_tostring|substring|strlen|strcat|strcat_delim|strcat_array|split|replace|tolower|toupper|trim|trim_start|trim_end|countof|indexof|isempty|isnotempty|isnotnull|isnull|case|iff|coalesce|todynamic|tostring|toint|tolong|toreal|tobool|todecimal|toguid|tohex)\b/i;

const keywords = /\b(and|or|not|in|has|contains|startswith|endswith|matches regex|like|between|is null|is not null|asc|desc|nulls first|nulls last|by|on|kind|inner|outer|left|right|fullouter|leftanti|rightanti|leftsemi|rightsemi|innerunique|leftantisemi|rightantisemi)\b/i;

export const sentinelKQL = StreamLanguage.define({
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
        if (stream.match(/\/\/.*$/)) {
            return "comment";
        }
        if (stream.match(/"(?:[^\\"]|\\.)*"/) || stream.match(/'(?:[^\\']|\\.)*'/) || stream.match(/@"[^"]*"/)) {
            return "string";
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
        if (stream.match(/\b[A-Z]\w+\b/)) {
            return "variable-2";
        }
        if (stream.match(/\b\d+(\.\d+)?(e[+-]?\d+)?(ms|s|m|h|d)?\b/i)) {
            return "number";
        }
        if (stream.match(/[+\-*/%=<>!&~]/)) {
            return "operator";
        }
        if (stream.match(/\|/)) {
            return "punctuation";
        }
        stream.next();
        return null;
    }
});
