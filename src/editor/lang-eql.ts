// Language mode reused from CraftedSignal platform web/assets/js/cm.
import { StreamLanguage } from "@codemirror/language";

const ecsFields = /\b(process\.(?:name|executable|command_line|pid|working_directory|entity_id|parent\.(?:name|executable|command_line|pid)|pe\.(?:original_file_name|company|product|description|imphash)|hash\.(?:md5|sha1|sha256))|user\.name|host\.name|source\.(?:ip|port|bytes|domain)|destination\.(?:ip|port|bytes|domain)|network\.(?:transport|direction|protocol)|dns\.question\.(?:name|type)|file\.(?:path|name|extension|created|hash\.(?:md5|sha1|sha256))|registry\.(?:path|value|data\.strings)|dll\.path|event\.(?:category|code|action|type|outcome)|winlog\.event_data\.[A-Za-z_]+|powershell\.file\.script_block_text)\b/;

const categories = /\b(process|network|file|registry|library|driver|authentication|dns|iam|malware|web|any)(?=\s+where\b)/;

const keywords = /\b(where|sequence|sample|join|until|by|with|maxspan|runs|of|head|tail|and|or|not|in|in~|like|like~|regex|regex~|true|false|null)\b/;

const functions = /\b(add|between|cidrMatch|concat|divide|endsWith|indexOf|length|modulo|multiply|number|startsWith|string|stringContains|substring|subtract|wildcard|match)(?=\s*\()/;

export const elasticEQL = StreamLanguage.define({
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
        if (stream.match(/"""(?:[^"]|"(?!""))*"""/) || stream.match(/"(?:[^\\"]|\\.)*"/)) {
            return "string";
        }
        if (stream.match(categories)) {
            return "keyword";
        }
        if (stream.match(keywords)) {
            return "keyword";
        }
        if (stream.match(functions)) {
            return "builtin";
        }
        if (stream.match(ecsFields)) {
            return "variable-2";
        }
        if (stream.match(/\b\d+(\.\d+)?\b/)) {
            return "number";
        }
        if (stream.match(/[:=!<>~|]+/)) {
            return "operator";
        }
        if (stream.match(/[A-Za-z_][\w.]*/)) {
            return "variable";
        }
        stream.next();
        return null;
    },
    languageData: {
        commentTokens: { line: "//", block: { open: "/*", close: "*/" } },
    },
});
