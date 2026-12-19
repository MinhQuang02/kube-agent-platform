// Vite empties dist on every build; the Go package that embeds it needs the
// directory to exist in a fresh checkout, so the placeholder is restored.
import { writeFileSync } from "node:fs";

writeFileSync(new URL("../dist/.gitkeep", import.meta.url), "");
