import { createContext, useContext, useEffect, useState } from "react";

type Theme = "light" | "dark";
const KEY = "litepay-theme";

const sysTheme = (): Theme =>
  typeof window !== "undefined" && window.matchMedia?.("(prefers-color-scheme: dark)").matches ? "dark" : "light";

function activeTheme(): Theme {
  try {
    const s = localStorage.getItem(KEY);
    if (s === "light" || s === "dark") return s;
  } catch { /* ignore */ }
  return sysTheme();
}

export function useThemeState() {
  const [theme, setTheme] = useState<Theme>(activeTheme);

  useEffect(() => {
    const root = document.documentElement;
    root.dataset.theme = theme;
    root.classList.toggle("dark", theme === "dark");
    const meta = document.querySelector<HTMLMetaElement>('meta[name="color-scheme"]');
    if (meta) meta.content = theme;
  }, [theme]);

  useEffect(() => {
    const media = window.matchMedia?.("(prefers-color-scheme: dark)");
    const onMedia = () => setTheme(activeTheme());
    const onStorage = (e: StorageEvent) => { if (e.key === KEY || e.key === null) setTheme(activeTheme()); };
    media?.addEventListener?.("change", onMedia);
    window.addEventListener("storage", onStorage);
    return () => {
      media?.removeEventListener?.("change", onMedia);
      window.removeEventListener("storage", onStorage);
    };
  }, []);

  const toggle = () => {
    const next = theme === "dark" ? "light" : "dark";
    try {
      if (next === sysTheme()) localStorage.removeItem(KEY);
      else localStorage.setItem(KEY, next);
    } catch { /* Keep the in-memory preference when storage is unavailable. */ }
    setTheme(next);
  };

  return { theme, toggle };
}

export const ThemeContext = createContext<ReturnType<typeof useThemeState> | null>(null);

export function useTheme() {
  const value = useContext(ThemeContext);
  if (!value) throw new Error("Missing theme provider");
  return value;
}
