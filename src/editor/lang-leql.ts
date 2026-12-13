// Language mode reused from CraftedSignal platform web/assets/js/cm.
import { StreamLanguage, type StringStream } from "@codemirror/language";

const commands = /^(where|groupby|calculate|having|timeslice)\b/i;
const operators = /^(ICONTAINS-(?:ANY|ALL)|CONTAINS-(?:ANY|ALL)|ISTARTS-WITH-ANY|STARTS-WITH-ANY|IENDS-WITH-ANY|ENDS-WITH-ANY|ICONTAINS|CONTAINS|ISTARTS-WITH|STARTS-WITH|IENDS-WITH|ENDS-WITH|IIN|IN|AND|OR|NOT)\b/i;

function leqlToken(stream: StringStream) {
    if (stream.eatSpace()) {
        return null;
    }
    if (stream.peek() === "#") {
        stream.skipToEnd();
        return "comment";
    }
    if (stream.match(commands)) {
        return "keyword";
    }
    if (stream.match(/^("[^"]*"|'[^']*')/)) {
        return "string";
    }
    if (stream.match(/^\d+(\.\d+)?([smhdw])?\b/i)) {
        return "number";
    }
    if (stream.match(operators)) {
        return "operator";
    }
    if (stream.match(/^[A-Za-z_][A-Za-z0-9_.-]*/)) {
        return "propertyName";
    }
    if (stream.match(/^[=<>!]+|^,|^\(|^\)|^\[|^\]|^\||^:/)) {
        return "operator";
    }
    stream.next();
    return null;
}

export const leqlText = StreamLanguage.define({
    token: leqlToken,
    languageData: { commentTokens: { line: "#" } }
});
