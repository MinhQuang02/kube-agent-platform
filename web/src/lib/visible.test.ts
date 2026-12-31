import { describe, expect, it } from "vitest";
import { visibleParts } from "./visible";

const shown = (s: string) =>
  visibleParts(s)
    .map((p) => (p.hidden ? `[${p.text}]` : p.text))
    .join("");

describe("visibleParts", () => {
  it.each([
    ["plain text", "plain text"],
    ["two\nlines\r\nand a\ttab", "two\nlines\r\nand a\ttab"],
    ["Đã gửi ❤️ 你好 مرحبا", "Đã gửi ❤️ 你好 مرحبا"],
    ["user\u202emoc.elpmaxe@", "user[\\u202e]moc.elpmaxe@"],
    ["pay\u200bpal", "pay[\\u200b]pal"],
    ["\u001b[2Jcleared", "[\\u001b][2Jcleared"],
    ["over\rwritten", "over[\\u000d]written"],
    ["tag\u{e0041}", "tag[\\u{e0041}]"],
    ["\ud800", "[\\ud800]"],
    ["", ""],
  ])("shows hidden characters of %j", (text, want) => {
    expect(shown(text)).toBe(want);
  });
});
