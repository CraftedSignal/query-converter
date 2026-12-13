// Language mode reused from CraftedSignal platform web/assets/js/cm.
import { StreamLanguage } from "@codemirror/language";

var topLevelKeys = /^(title|id|status|description|author|date|modified|references|tags|logsource|detection|fields|falsepositives|level|related|condition)\s*$/;
var sigmaLevels = /^(informational|low|medium|high|critical)\s*$/;
var sigmaStatus = /^(test|experimental|stable|deprecated|unsupported)\s*$/;
var fieldModifiers = /\|(contains|endswith|startswith|base64|base64offset|re|cidr|all|windash|wide|utf8|cased)/;

export const sigmaYAML = StreamLanguage.define({
    startState: function () {
        return { inValue: false, indent: 0 };
    },
    token: function (stream, state) {
        // Comments
        if (stream.match(/^\s*#/)) { stream.skipToEnd(); return "comment"; }

        // Beginning of line — check for key: pattern
        if (stream.sol()) {
            state.inValue = false;
            state.indent = stream.indentation();

            // List item marker
            if (stream.match(/^(\s*-\s+)/)) {
                state.inValue = true;
                return "operator";
            }

            // Key: value pair
            var keyMatch = stream.match(/^(\s*)([\w|.]+)(\s*:\s*)/);
            if (keyMatch && typeof keyMatch !== 'boolean') {
                state.inValue = true;
                var key = keyMatch[2];
                // Check for field modifiers in key
                if (fieldModifiers.test(key)) {
                    return "meta";
                }
                if (state.indent === 0 && topLevelKeys.test(key)) {
                    return "keyword";
                }
                if (key === "condition" || key === "selection" || key === "filter") {
                    return "keyword";
                }
                return "meta";
            }

            // Bare key without value (like "selection:")
            if (stream.match(/^(\s*)([\w|.]+)\s*$/)) {
                return "meta";
            }
        }

        // Values
        if (state.inValue) {
            // Quoted strings
            if (stream.match(/"(?:[^\\"]|\\.)*"/) || stream.match(/'(?:[^\\']|\\.)*'/)) {
                return "string";
            }
            // Booleans
            if (stream.match(/\b(true|false)\b/i)) { return "atom"; }
            // Numbers
            if (stream.match(/\b\d+(\.\d+)?\b/)) { return "number"; }
            // MITRE tags
            if (stream.match(/attack\.\w[\w.-]*/)) { return "tagName"; }
            // Sigma level/status values
            if (stream.match(sigmaLevels)) { return "className"; }
            if (stream.match(sigmaStatus)) { return "className"; }
            // Wildcard patterns
            if (stream.match(/\*[\w.*]*/)) { return "string"; }
            if (stream.match(/[\w.*]+\*/)) { return "string"; }
        }

        stream.next();
        return null;
    }
});
