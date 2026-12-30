import { useQueryClient } from "@tanstack/react-query";
import { Check, ChevronDown, LogOut, Monitor, Moon, Sun } from "lucide-react";
import { DropdownMenu as M } from "radix-ui";
import { useState } from "react";
import { request } from "@/api/client";
import { useConfig, useSession } from "@/api/queries";
import { saveTheme, storedTheme, type Theme } from "@/lib/theme";

const themes = [
  { value: "system", label: "System", icon: Monitor },
  { value: "light", label: "Light", icon: Sun },
  { value: "dark", label: "Dark", icon: Moon },
] as const;

const item =
  "flex cursor-default items-center gap-2 rounded-md px-2 py-1.5 text-sm outline-none select-none data-[highlighted]:bg-raised [&_svg]:size-4 [&_svg]:text-muted";

/** The signed-in user, the color theme and sign-out. */
export function UserMenu() {
  const qc = useQueryClient();
  const session = useSession();
  const config = useConfig();
  const [theme, setTheme] = useState<Theme>(storedTheme);
  const username = session.data?.username ?? "";
  const groups = session.data?.groups ?? [];
  const signOut = async () => {
    await request("/api/session", { method: "DELETE" });
    qc.removeQueries({ predicate: (q) => q.queryKey[0] !== "config" && q.queryKey[0] !== "session" });
    await qc.invalidateQueries({ queryKey: ["session"] });
  };
  return (
    <M.Root>
      <M.Trigger
        className="flex h-9 min-w-0 items-center gap-2 rounded-lg px-1.5 text-sm hover:bg-raised data-[state=open]:bg-raised"
        aria-label={`Account of ${username}`}
      >
        <span
          className="flex size-6 shrink-0 items-center justify-center rounded-full bg-accent-soft text-xs font-semibold text-link uppercase"
          aria-hidden
        >
          {username.replace(/^system:serviceaccount:[^:]+:/, "").charAt(0)}
        </span>
        <span className="hidden max-w-56 truncate sm:block">{username}</span>
        <ChevronDown className="size-4 shrink-0 text-muted" aria-hidden />
      </M.Trigger>
      <M.Portal>
        <M.Content
          align="end"
          sideOffset={6}
          className="z-50 w-64 rounded-xl border border-line bg-surface p-1.5 text-ink shadow-pop"
        >
          <div className="px-2 pt-1 pb-2">
            <div className="text-sm font-medium break-all">{username}</div>
            {groups.length > 0 && (
              <div className="mt-0.5 max-h-24 overflow-y-auto text-xs break-all text-muted">{groups.join(", ")}</div>
            )}
          </div>
          <M.Separator className="my-1 h-px bg-line" />
          <M.Label className="px-2 py-1 text-xs font-medium text-muted">Theme</M.Label>
          <M.RadioGroup
            value={theme}
            onValueChange={(v) => {
              setTheme(v as Theme);
              saveTheme(v as Theme);
            }}
          >
            {themes.map(({ value, label, icon: Icon }) => (
              <M.RadioItem key={value} value={value} className={item} onSelect={(e) => e.preventDefault()}>
                <Icon aria-hidden />
                {label}
                <M.ItemIndicator className="ml-auto">
                  <Check aria-hidden />
                </M.ItemIndicator>
              </M.RadioItem>
            ))}
          </M.RadioGroup>
          {config.data?.auth === "token" && (
            <>
              <M.Separator className="my-1 h-px bg-line" />
              <M.Item className={item} onSelect={() => void signOut()}>
                <LogOut aria-hidden />
                Sign out
              </M.Item>
            </>
          )}
        </M.Content>
      </M.Portal>
    </M.Root>
  );
}
