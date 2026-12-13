// Language mode reused from CraftedSignal platform web/assets/js/cm.
import { StreamLanguage } from "@codemirror/language";

const fieldNames = /\b(event_simpleName|ComputerName|UserName|ProcessId|ParentProcessId|CommandLine|ImageFileName|SHA256HashData|MD5HashData|TargetProcessId|SourceProcessId|aid|cid|timestamp|event_platform|aip|LocalAddressIP4|RemoteAddressIP4|LocalPort|RemotePort|Protocol|ConnectionDirection|DomainName|TreeId|FileName|FilePath|RegObjectName|RegValueName|ServiceName|ServiceDisplayName|ContextBaseFileName|ContextProcessId)\b/i;

const keywords = /\b(IN|NOTIN|LIKE|MATCH)\b/i;

export const crowdstrikeFQL = StreamLanguage.define({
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
        if (stream.match(/"(?:[^\\"]|\\.)*"/) || stream.match(/'(?:[^\\']|\\.)*'/)) {
            return "string";
        }
        if (stream.match(keywords)) {
            return "keyword";
        }
        if (stream.match(fieldNames)) {
            return "variable-2";
        }
        if (stream.match(/\b\d+(\.\d+)?\b/)) {
            return "number";
        }
        if (stream.match(/[+\-*/%=<>!&|]/) || stream.match(/AND|OR|NOT/i)) {
            return "operator";
        }
        stream.next();
        return null;
    }
});
