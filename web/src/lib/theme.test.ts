import { applyTheme, saveTheme, storedTheme } from "./theme";

describe("theme", () => {
  afterEach(() => {
    localStorage.clear();
    applyTheme("system");
  });

  it("follows the system until a theme is chosen", () => {
    expect(storedTheme()).toBe("system");
    saveTheme("dark");
    expect(storedTheme()).toBe("dark");
    expect(document.documentElement).toHaveAttribute("data-theme", "dark");
    saveTheme("system");
    expect(storedTheme()).toBe("system");
    expect(document.documentElement).not.toHaveAttribute("data-theme");
  });

  it("ignores unknown stored values", () => {
    localStorage.setItem("kap-console.theme", "sepia");
    expect(storedTheme()).toBe("system");
  });
});
