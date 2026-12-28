// The engine counts in UTF-8 bytes; JavaScript strings and the editors count in
// UTF-16 code units, with every line break as one. This is the only conversion.
export interface ByteRange { start: number; end: number; }
export interface EditorRange { from: number; to: number; }

export function editorRanges(text: string): (range: ByteRange) => EditorRange {
  const positions: number[] = [];
  let position = 0;
  let previous = '';
  for (const character of text) {
    // The editor keeps CR LF as one line break.
    if (previous === '\r' && character === '\n') position--;
    const code = character.codePointAt(0)!;
    for (let bytes = code < 0x80 ? 1 : code < 0x800 ? 2 : code < 0x10000 ? 3 : 4; bytes; bytes--) positions.push(position);
    position += character.length;
    previous = character;
  }
  positions.push(position);
  const at = (byte: number): number => positions[Math.max(0, Math.min(byte, positions.length - 1))]!;
  return range => ({ from: at(range.start), to: at(Math.max(range.start, range.end)) });
}
