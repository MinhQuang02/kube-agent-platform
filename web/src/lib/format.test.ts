import { age, axisDollars, costFormat, count, dollars, humanDuration, moneyToMicros, percent, roundDollars, sentence, shortDuration, timeUntil } from "./format";

describe("dollars", () => {
  it.each([
    [0, "$0.00"],
    [6310, "$0.00631"],
    [12_500_000, "$12.50"],
    [1_234_567, "$1.234567"],
    [-500_000, "-$0.50"],
  ])("formats %d micros as %s", (micros, want) => {
    expect(dollars(micros)).toBe(want);
  });
});

describe("rounded dollars", () => {
  it.each([
    [0, "$0.00"],
    [12, "$0.000012"],
    [6310, "$0.0063"],
    [123_456, "$0.1235"],
    [1_234_567, "$1.23"],
    [1_204_567_891, "$1,204.57"],
  ])("rounds %d micros to %s", (micros, want) => {
    expect(roundDollars(micros)).toBe(want);
  });

  it("compares costs in the same unit", () => {
    expect([2_500_000, 250_000, 900, 0].map(costFormat(2_500_000))).toEqual(["$2.50", "$0.25", "<$0.01", "$0.00"]);
    expect(costFormat(40_000)(900)).toBe("$0.0009");
  });

  it("shortens the labels of an axis", () => {
    expect([0, 500_000, 20_000_000, 1_500_000_000].map(axisDollars)).toEqual(["$0", "$0.50", "$20", "$1.5K"]);
  });
});

describe("moneyToMicros", () => {
  it.each([
    [undefined, 0],
    ["", 0],
    ["12", 12_000_000],
    ["0.5", 500_000],
    ["1.2345678", 1_234_567],
    ["abc", 0],
  ])("parses %s", (money, want) => {
    expect(moneyToMicros(money)).toBe(want);
  });
});

describe("count", () => {
  it("groups small counts and abbreviates large ones", () => {
    expect(count(9999)).toBe("9,999");
    expect(count(12_345)).toBe("12.3K");
    expect(count(4_500_000)).toBe("4.5M");
  });
});

describe("durations", () => {
  it.each([
    [45_000, "45s"],
    [150_000, "2m30s"],
    [30 * 60_000, "30m"],
    [(3 * 60 + 12) * 60_000, "3h12m"],
    [20 * 3_600_000, "20h"],
    [(4 * 24 + 2) * 3_600_000, "4d2h"],
    [30 * 24 * 3_600_000, "30d"],
  ])("humanDuration(%d) is %s", (ms, want) => {
    expect(humanDuration(ms)).toBe(want);
  });

  it("formats short durations with fractions", () => {
    expect(shortDuration(830)).toBe("830ms");
    expect(shortDuration(3200)).toBe("3.2s");
    expect(shortDuration(-1)).toBe("0s");
  });

  it("formats ages of timestamps", () => {
    const now = Date.parse("2026-12-19T10:00:00Z");
    expect(age("2026-12-19T09:59:15Z", now)).toBe("45s");
    expect(age(undefined, now)).toBe("-");
    expect(age("not a time", now)).toBe("-");
  });

  it("formats the time left until timestamps", () => {
    const now = Date.parse("2026-12-19T10:00:00Z");
    expect(timeUntil("2026-12-19T10:27:00Z", now)).toBe("27m");
    expect(timeUntil("2026-12-19T09:00:00Z", now)).toBe("0s");
    expect(timeUntil(undefined, now)).toBe("-");
  });
});

describe("percent", () => {
  it("rounds above ten percent and keeps one decimal below", () => {
    expect(percent(0)).toBe("0%");
    expect(percent(0.0525)).toBe("5.3%");
    expect(percent(0.8)).toBe("80%");
    expect(percent(Number.NaN)).toBe("-");
  });
});

describe("sentence", () => {
  it("starts with a capital letter and keeps the rest", () => {
    expect(sentence("gate errors failed: 5 of kap-1")).toBe("Gate errors failed: 5 of kap-1");
    expect(sentence("")).toBe("");
  });
});
