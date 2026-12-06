import { useCallback, useEffect, useState } from "react";

export type Theme = "light" | "dark";

const KEY = "litepay-theme";

function getSystemTheme(): Theme {
  if (typeof window !== "undefined" && window.matchMedia?.("(prefers-color-scheme: dark)").matches) {
    return "dark";
  }
  return "light";
}

function getActiveTheme(): Theme {
  try {
    const stored = localStorage.getItem(KEY);
    if (stored === "light" || stored === "dark") return stored;
  } catch {
    // ignore storage restrictions
  }
  return getSystemTheme();
}

function applyTheme(theme: Theme) {
  const root = document.documentElement;
  root.dataset.theme = theme;
  root.classList.toggle("dark", theme === "dark");
  const meta = document.querySelector<HTMLMetaElement>('meta[name="color-scheme"]');
  if (meta) meta.content = theme;
}

export function useTheme() {
  const [theme, setTheme] = useState<Theme>(() => getActiveTheme());

  useEffect(() => {
    applyTheme(theme);
  }, [theme]);

  useEffect(() => {
    const media = window.matchMedia?.("(prefers-color-scheme: dark)");
    const onMedia = () => {
      try {
        const stored = localStorage.getItem(KEY);
        if (stored !== "light" && stored !== "dark") {
          setTheme(getSystemTheme());
        }
      } catch {
        setTheme(getSystemTheme());
      }
    };
    const onStorage = (e: StorageEvent) => {
      if (e.key === KEY || e.key === null) {
        setTheme(getActiveTheme());
      }
    };
    media?.addEventListener?.("change", onMedia);
    window.addEventListener("storage", onStorage);
    return () => {
      media?.removeEventListener?.("change", onMedia);
      window.removeEventListener("storage", onStorage);
    };
  }, []);

  const toggle = useCallback(() => {
    setTheme((prev) => {
      const next: Theme = prev === "dark" ? "light" : "dark";
      const sys = getSystemTheme();
      try {
        if (next === sys) {
          localStorage.removeItem(KEY);
        } else {
          localStorage.setItem(KEY, next);
        }
      } catch {
        // ignore
      }
      return next;
    });
  }, []);

  return { theme, toggle };
}
