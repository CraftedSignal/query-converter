// Dark theme reused from CraftedSignal platform web/assets/js/cm/theme.js.
import { EditorView } from "@codemirror/view";
import { HighlightStyle, syntaxHighlighting } from "@codemirror/language";
import { tags as t } from "@lezer/highlight";

// ── Dark Theme ──

const darkTheme = EditorView.theme({
    "&": {
        backgroundColor: "rgba(17, 24, 39, 0.4)",
        color: "#e5e7eb",
        height: "auto",
        minHeight: "260px",
        fontFamily: "ui-monospace, SFMono-Regular, 'SF Mono', Menlo, Monaco, Consolas, 'Liberation Mono', 'Courier New', monospace",
        fontSize: "13px",
        lineHeight: "1.6"
    },
    ".cm-scroller": {
        minHeight: "260px",
        overflow: "auto"
    },
    ".cm-gutters": {
        backgroundColor: "rgba(17, 24, 39, 0.6)",
        borderRight: "1px solid rgba(55, 65, 81, 0.3)",
        paddingRight: "4px",
        color: "#6b7280"
    },
    ".cm-lineNumbers .cm-gutterElement": {
        padding: "0 8px",
        minWidth: "32px",
        textAlign: "right"
    },
    ".cm-cursor, .cm-dropCursor": {
        borderLeftColor: "#3b82f6",
        borderLeftWidth: "2px"
    },
    "&.cm-focused .cm-selectionBackground, .cm-selectionBackground": {
        backgroundColor: "rgba(59, 130, 246, 0.2)"
    },
    "&.cm-focused .cm-selectionBackground": {
        backgroundColor: "rgba(59, 130, 246, 0.3)"
    },
    ".cm-activeLine": {
        backgroundColor: "rgba(55, 65, 81, 0.2)"
    },
    ".cm-matchingBracket": {
        color: "#10b981 !important",
        backgroundColor: "rgba(16, 185, 129, 0.1)",
        fontWeight: "bold"
    },
    ".cm-nonmatchingBracket": {
        color: "#ef4444 !important",
        backgroundColor: "rgba(239, 68, 68, 0.1)"
    },
    ".cm-searchMatch": {
        backgroundColor: "rgba(251, 191, 36, 0.3)"
    },
    ".cm-selectionMatch": {
        backgroundColor: "rgba(251, 191, 36, 0.15)"
    },
    "&.cm-focused": {
        outline: "none"
    },
    // Autocomplete dropdown
    ".cm-tooltip.cm-tooltip-autocomplete": {
        backgroundColor: "#1f2937",
        border: "1px solid rgba(55, 65, 81, 0.5)",
        borderRadius: "8px",
        boxShadow: "0 10px 25px rgba(0, 0, 0, 0.5)",
        padding: "4px 0",
        maxHeight: "280px",
        fontFamily: "ui-monospace, SFMono-Regular, Menlo, Monaco, Consolas, monospace",
        fontSize: "12px"
    },
    ".cm-tooltip.cm-tooltip-autocomplete > ul > li": {
        padding: "6px 12px",
        color: "#e5e7eb",
        cursor: "pointer",
        whiteSpace: "nowrap"
    },
    ".cm-tooltip.cm-tooltip-autocomplete > ul > li[aria-selected]": {
        backgroundColor: "rgba(59, 130, 246, 0.2)",
        color: "#e5e7eb"
    },
    // Scrollbar styling
    ".cm-scroller::-webkit-scrollbar": {
        width: "10px",
        height: "10px"
    },
    ".cm-scroller::-webkit-scrollbar-track": {
        background: "rgba(17, 24, 39, 0.4)"
    },
    ".cm-scroller::-webkit-scrollbar-thumb": {
        background: "rgba(107, 114, 128, 0.5)",
        borderRadius: "5px"
    },
    ".cm-scroller::-webkit-scrollbar-thumb:hover": {
        background: "rgba(107, 114, 128, 0.7)"
    },
    // Placeholder
    ".cm-placeholder": {
        color: "#6b7280",
        fontStyle: "italic"
    }
}, { dark: true });

const darkHighlight = HighlightStyle.define([
    // Keywords (includes "keyword command" mapped to just keyword)
    { tag: t.keyword, color: "#7c9cbf", fontWeight: "600" },
    // Builtins
    { tag: t.standard(t.variableName), color: "#5ea3d0" },
    // Strings
    { tag: t.string, color: "#6ead7e" },
    // Numbers
    { tag: t.number, color: "#d4a574" },
    // Variables
    { tag: t.variableName, color: "#e5e7eb" },
    // variable-2 → special(variableName)
    { tag: t.special(t.variableName), color: "#a8b5d1" },
    // Operators
    { tag: t.operator, color: "#9ca3af" },
    // Pipe (mapped to punctuation to distinguish from regular operators)
    { tag: t.punctuation, color: "#6b93c0", fontWeight: "700" },
    // Comments
    { tag: t.comment, color: "#6b7280", fontStyle: "italic" },
    // Brackets
    { tag: t.bracket, color: "#9ca3af" },
    // Properties
    { tag: t.propertyName, color: "#e5e7eb" },
    // Tags (MITRE tags) — "tag" → "tagName"
    { tag: t.tagName, color: "#f87171" },
    // Atoms (true, false, null)
    { tag: t.atom, color: "#c9b37a" },
    // Meta (def → meta)
    { tag: t.meta, color: "#a8b5d1", fontWeight: "600" },
    // Qualifiers → className
    { tag: t.className, color: "#c9b37a" },
    // Types
    { tag: t.typeName, color: "#6ba5a0" },
    // Links
    { tag: t.link, color: "#6b93c0", textDecoration: "underline" },
    // Headings
    { tag: t.heading, color: "#9ca3af", fontWeight: "600" },
    // Errors
    { tag: t.invalid, color: "#fee2e2", backgroundColor: "rgba(239, 68, 68, 0.2)" }
]);


export const craftedSignalTheme = [darkTheme, syntaxHighlighting(darkHighlight)];
