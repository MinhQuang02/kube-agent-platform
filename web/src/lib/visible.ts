/**
 * Characters that a reader does not see, or that change how the text around
 * them is displayed: control characters other than line breaks and tabs,
 * format characters such as zero-width spaces and bidirectional overrides,
 * blank letters, variation selectors other than the one of emoji, and lone
 * surrogates.
 */
const HIDDEN = /[\p{Cc}\p{Cf}\p{Cs}\p{Zl}\p{Zp}]|[\u115f\u1160\u3164\uffa0]|[\ufe00-\ufe0e]|[\u{e0100}-\u{e01ef}]/gu;

export interface TextPart {
  text: string;
  /** Whether the part is an escape sequence that stands for a hidden character. */
  hidden: boolean;
}

/**
 * Splits text into parts to display, with an escape sequence in place of each
 * hidden character, so that text an agent wrote cannot look like other text.
 */
export function visibleParts(text: string): TextPart[] {
  const parts: TextPart[] = [];
  let last = 0;
  for (const m of text.matchAll(HIDDEN)) {
    const c = m[0];
    if (c === "\n" || c === "\t" || (c === "\r" && text[m.index + 1] === "\n")) continue;
    if (m.index > last) parts.push({ text: text.slice(last, m.index), hidden: false });
    parts.push({ text: escape(c), hidden: true });
    last = m.index + c.length;
  }
  if (last < text.length) parts.push({ text: text.slice(last), hidden: false });
  return parts;
}

function escape(c: string): string {
  const code = c.codePointAt(0) ?? 0;
  return code > 0xffff ? `\\u{${code.toString(16)}}` : `\\u${code.toString(16).padStart(4, "0")}`;
}
