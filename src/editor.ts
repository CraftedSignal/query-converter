// Bounded standalone adaptation of the platform's CM6 editor.js. Language modes
// and the CraftedSignal dark theme live alongside this adapter unchanged.
import { EditorState, Compartment, StateEffect, StateField } from '@codemirror/state';
import { EditorView, Decoration, lineNumbers, highlightSpecialChars, highlightActiveLine, keymap, placeholder } from '@codemirror/view';
import { indentOnInput, bracketMatching } from '@codemirror/language';
import { closeBrackets, closeBracketsKeymap } from '@codemirror/autocomplete';
import { defaultKeymap, history, historyKeymap } from '@codemirror/commands';
import { highlightSelectionMatches, search, searchKeymap } from '@codemirror/search';
import { craftedSignalTheme } from './editor/theme.ts';
import { sentinelKQL } from './editor/lang-kql.ts';
import { splunkSPL } from './editor/lang-splunk.ts';
import { crowdstrikeFQL } from './editor/lang-fql.ts';
import { elasticEQL } from './editor/lang-eql.ts';
import { leqlText } from './editor/lang-leql.ts';
import { sigmaYAML } from './editor/lang-sigma.ts';
import editorStyles from './editor/editor.css?url';
import type { Language } from './types.ts';
import type { EditorRange } from './offsets.ts';
import type { DecorationSet } from '@codemirror/view';

/** A part of the document that is kept as text; a lossy one is not translated. */
export interface Mark extends EditorRange { lossy: boolean; }

const setMarks = StateEffect.define<Mark[]>();
const carried = Decoration.mark({ class: 'cm-carried' });
const lossy = Decoration.mark({ class: 'cm-carried cm-carried-lossy' });
const markField = StateField.define<DecorationSet>({
  create: () => Decoration.none,
  update(value, transaction) {
    for (const effect of transaction.effects) {
      if (effect.is(setMarks)) return Decoration.set(effect.value.filter(mark => mark.to > mark.from).map(mark => (mark.lossy ? lossy : carried).range(mark.from, mark.to)), true);
    }
    return value.map(transaction.changes);
  },
  provide: field => EditorView.decorations.from(field),
});

const modes = { kql: sentinelKQL, spl: splunkSPL, fql: crowdstrikeFQL, eql: elasticEQL, leql: leqlText, sigma: sigmaYAML };

export function createQueryEditor(options: {
  parent: HTMLElement;
  language: Language;
  label: string;
  description: string;
  placeholder: string;
  readOnly?: boolean;
  onChange?: () => void;
}) {
  const language = new Compartment();
  const example = new Compartment();
  let currentLanguage = options.language;
  let currentPlaceholder = options.placeholder;
  const root = options.parent.attachShadow({ mode: 'open' });
  // style-mod natively uses adoptedStyleSheets in a ShadowRoot. This keeps all
  // CM-generated CSS in CSSOM and preserves production's style-src 'self'.
  const stylesheet = document.createElement('link');
  stylesheet.rel = 'stylesheet'; stylesheet.href = editorStyles;
  const description = document.createElement('span');
  description.id = 'editor-description'; description.hidden = true;
  description.textContent = options.description;
  root.append(stylesheet, description);

  const view = new EditorView({
    root,
    parent: root,
    state: EditorState.create({ extensions: [
      lineNumbers(), highlightSpecialChars(), indentOnInput(),
      highlightSelectionMatches(), highlightActiveLine(), bracketMatching(),
      craftedSignalTheme, language.of(modes[options.language]), markField,
      EditorView.lineWrapping, EditorState.tabSize.of(2),
      example.of(placeholder(options.placeholder)), history(), search({ top: true }),
      keymap.of([...closeBracketsKeymap, ...defaultKeymap, ...historyKeymap, ...searchKeymap]),
      ...(options.readOnly ? [EditorState.readOnly.of(true), EditorView.editable.of(false)] : [closeBrackets()]),
      EditorView.contentAttributes.of({
        role: 'textbox', 'aria-label': options.label, 'aria-multiline': 'true',
        'aria-readonly': String(!!options.readOnly), 'aria-describedby': description.id,
        spellcheck: 'false', autocorrect: 'off', autocapitalize: 'off',
        ...(options.readOnly ? { tabindex: '0' } : {}),
      }),
      EditorView.updateListener.of(update => { if (update.docChanged) options.onChange?.(); }),
    ] }),
  });

  return {
    getValue: () => view.state.doc.toString(),
    setValue(value: string) {
      if (value !== view.state.doc.toString()) view.dispatch({ changes: { from: 0, to: view.state.doc.length, insert: value } });
    },
    setLanguage(value: Language) {
      if (value === currentLanguage) return;
      currentLanguage = value;
      view.dispatch({ effects: language.reconfigure(modes[value]) });
    },
    setPlaceholder(value: string) {
      if (value === currentPlaceholder) return;
      currentPlaceholder = value;
      view.dispatch({ effects: example.reconfigure(placeholder(value)) });
    },
    setBusy(busy: boolean) { view.contentDOM.setAttribute('aria-busy', String(busy)); },
    setMarks(marks: Mark[]) { view.dispatch({ effects: setMarks.of(marks) }); },
    select({ from, to }: EditorRange) {
      options.parent.scrollIntoView({ block: 'nearest' });
      view.focus();
      view.dispatch({ selection: { anchor: from, head: to }, scrollIntoView: true });
    },
    selectAll() { view.dispatch({ selection: { anchor: 0, head: view.state.doc.length } }); view.focus(); },
  };
}
