import React, { createContext, useCallback, useContext, useEffect, useState } from "react";
import { AlertTriangle, Check, CheckCircle2, Copy, Loader2, Moon, Sun, X, XCircle } from "lucide-react";
import { copyText } from "../lib/api";
import { useTheme } from "../lib/theme";

export function cn(...classes: Array<string | false | null | undefined>) {
  return classes.filter(Boolean).join(" ");
}

export function BrandMark({ className = "w-7 h-7" }: { className?: string }) {
  return (
    <svg viewBox="0 0 36 36" fill="none" className={className} aria-hidden="true">
      <rect x="2" y="2" width="32" height="32" rx="9" fill="currentColor" fillOpacity="0.12" />
      <rect x="2.75" y="2.75" width="30.5" height="30.5" rx="8.25" stroke="currentColor" strokeWidth="1.75" />
      <path fill="currentColor" d="M10.5 10.5h3.2v11.8h6.2v3.2h-9.4V10.5Z" />
      <rect x="17" y="10.5" width="8.8" height="3.2" rx="1" fill="currentColor" />
      <rect x="17" y="16.4" width="8.8" height="3.2" rx="1" fill="currentColor" />
      <rect x="22.6" y="22.3" width="3.2" height="3.2" rx="1" fill="currentColor" />
    </svg>
  );
}

export function ThemeToggle({ className }: { className?: string }) {
  const { theme, toggle } = useTheme();
  const label = theme === "dark" ? "切换浅色模式" : "切换深色模式";
  return (
    <button
      type="button"
      onClick={toggle}
      aria-label={label}
      title={label}
      className={cn(
        "inline-flex h-9 w-9 items-center justify-center rounded-lg border border-slate-200/80 bg-white/80 text-slate-600 transition hover:border-slate-300 hover:bg-slate-100 hover:text-slate-900 dark:border-white/10 dark:bg-white/5 dark:text-slate-300 dark:hover:border-white/20 dark:hover:bg-white/10 dark:hover:text-white cursor-pointer",
        className
      )}
    >
      {theme === "dark" ? <Sun className="h-4 w-4" /> : <Moon className="h-4 w-4" />}
    </button>
  );
}

interface ButtonProps extends React.ButtonHTMLAttributes<HTMLButtonElement> {
  variant?: "primary" | "secondary" | "outline" | "ghost" | "danger";
  size?: "xs" | "sm" | "md" | "lg";
  loading?: boolean;
}

export function Button({
  variant = "primary",
  size = "md",
  loading = false,
  disabled,
  className,
  children,
  ...rest
}: ButtonProps) {
  const base =
    "inline-flex items-center justify-center gap-2 font-medium transition-all duration-150 focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-emerald-500 disabled:opacity-50 disabled:cursor-not-allowed cursor-pointer select-none";
  const variants: Record<string, string> = {
    primary:
      "bg-emerald-600 text-white shadow-sm shadow-emerald-600/20 hover:bg-emerald-700 active:scale-[0.99] dark:bg-emerald-500 dark:text-slate-950 dark:hover:bg-emerald-400",
    secondary:
      "bg-slate-100 text-slate-800 hover:bg-slate-200/80 dark:bg-white/10 dark:text-slate-100 dark:hover:bg-white/15",
    outline:
      "border border-slate-200 bg-white text-slate-700 shadow-2xs hover:border-slate-300 hover:bg-slate-50 hover:text-slate-900 dark:border-white/12 dark:bg-white/5 dark:text-slate-200 dark:hover:border-white/20 dark:hover:bg-white/10",
    ghost:
      "text-slate-600 hover:bg-slate-100 hover:text-slate-900 dark:text-slate-300 dark:hover:bg-white/8 dark:hover:text-white",
    danger:
      "bg-rose-600 text-white shadow-sm shadow-rose-600/20 hover:bg-rose-700 dark:bg-rose-500/90 dark:hover:bg-rose-500",
  };
  const sizes: Record<string, string> = {
    xs: "h-7 px-2.5 text-xs rounded-md",
    sm: "h-8 px-3 text-xs rounded-lg",
    md: "h-10 px-4 text-sm rounded-lg",
    lg: "h-11 px-5 text-sm rounded-xl",
  };
  return (
    <button
      {...rest}
      disabled={disabled || loading}
      className={cn(base, variants[variant], sizes[size], className)}
    >
      {loading && <Loader2 className="h-4 w-4 animate-spin" />}
      {children}
    </button>
  );
}

export function Badge({
  tone = "neutral",
  dot = false,
  pulse = false,
  className,
  children,
}: {
  tone?: "emerald" | "blue" | "amber" | "danger" | "neutral";
  dot?: boolean;
  pulse?: boolean;
  className?: string;
  children: React.ReactNode;
}) {
  const tones: Record<string, string> = {
    emerald:
      "bg-emerald-50 text-emerald-700 ring-1 ring-inset ring-emerald-600/20 dark:bg-emerald-500/12 dark:text-emerald-300 dark:ring-emerald-400/25",
    blue: "bg-sky-50 text-sky-700 ring-1 ring-inset ring-sky-600/20 dark:bg-sky-500/12 dark:text-sky-300 dark:ring-sky-400/25",
    amber:
      "bg-amber-50 text-amber-800 ring-1 ring-inset ring-amber-600/20 dark:bg-amber-500/12 dark:text-amber-300 dark:ring-amber-400/25",
    danger:
      "bg-rose-50 text-rose-700 ring-1 ring-inset ring-rose-600/20 dark:bg-rose-500/12 dark:text-rose-300 dark:ring-rose-400/25",
    neutral:
      "bg-slate-100 text-slate-600 ring-1 ring-inset ring-slate-500/15 dark:bg-white/8 dark:text-slate-300 dark:ring-white/12",
  };
  const dotColor: Record<string, string> = {
    emerald: "bg-emerald-500 dark:bg-emerald-400",
    blue: "bg-sky-500 dark:bg-sky-400",
    amber: "bg-amber-500 dark:bg-amber-400",
    danger: "bg-rose-500 dark:bg-rose-400",
    neutral: "bg-slate-400",
  };
  return (
    <span
      className={cn(
        "inline-flex items-center gap-1.5 rounded-full px-2.5 py-0.5 text-xs font-medium whitespace-nowrap",
        tones[tone],
        className
      )}
    >
      {dot && (
        <span
          className={cn("h-1.5 w-1.5 rounded-full", dotColor[tone], pulse && "animate-pulse")}
        />
      )}
      {children}
    </span>
  );
}

export function OrderStatusBadge({ status }: { status: string }) {
  switch (status) {
    case "PAID":
      return <Badge tone="emerald" dot>已核销</Badge>;
    case "READY":
      return <Badge tone="blue" dot pulse>待核销</Badge>;
    case "PENDING":
      return <Badge tone="amber" dot>待选方式</Badge>;
    case "EXPIRED":
      return <Badge tone="neutral">已过期</Badge>;
    case "CANCELED":
      return <Badge tone="danger">已取消</Badge>;
    default:
      return <Badge tone="neutral">{status}</Badge>;
  }
}

export function Card({
  className,
  children,
  ...rest
}: React.HTMLAttributes<HTMLDivElement>) {
  return (
    <div
      {...rest}
      className={cn(
        "rounded-2xl border border-slate-200/80 bg-white shadow-sm shadow-slate-900/4 dark:border-white/8 dark:bg-[#0e131e] dark:shadow-black/30",
        className
      )}
    >
      {children}
    </div>
  );
}

export function Input({
  className,
  ...rest
}: React.InputHTMLAttributes<HTMLInputElement>) {
  return (
    <input
      {...rest}
      className={cn(
        "h-10 w-full rounded-lg border border-slate-200 bg-white px-3 text-sm text-slate-900 placeholder:text-slate-400 transition focus:border-emerald-500 focus:outline-none focus:ring-3 focus:ring-emerald-500/15 disabled:bg-slate-50 disabled:opacity-60 dark:border-white/12 dark:bg-white/4 dark:text-slate-100 dark:placeholder:text-slate-500 dark:focus:border-emerald-400 dark:focus:ring-emerald-400/20",
        className
      )}
    />
  );
}

export function CopyButton({
  value,
  label = "复制",
  copiedLabel = "已复制",
  variant = "outline",
  size = "sm",
  className,
  onError,
}: {
  value: string;
  label?: string;
  copiedLabel?: string;
  variant?: "primary" | "outline" | "secondary" | "ghost";
  size?: "xs" | "sm" | "md" | "lg";
  className?: string;
  onError?: () => void;
}) {
  const [copied, setCopied] = useState(false);

  const handleCopy = async () => {
    const ok = await copyText(value);
    if (ok) {
      setCopied(true);
      setTimeout(() => setCopied(false), 1600);
    } else {
      onError?.();
    }
  };

  return (
    <Button
      type="button"
      variant={variant}
      size={size}
      onClick={handleCopy}
      className={cn("shrink-0", className)}
    >
      {copied ? <Check className="h-3.5 w-3.5" /> : <Copy className="h-3.5 w-3.5" />}
      <span>{copied ? copiedLabel : label}</span>
    </Button>
  );
}

/* ---- Toast Notification System ---- */
export interface ToastMessage {
  id: number;
  tone: "success" | "warn" | "error";
  text: string;
}

const ToastContext = createContext<{
  push: (tone: ToastMessage["tone"], text: string) => void;
}>({ push: () => {} });

export function useToast() {
  return useContext(ToastContext);
}

export function ToastProvider({ children }: { children: React.ReactNode }) {
  const [items, setItems] = useState<ToastMessage[]>([]);

  const push = useCallback((tone: ToastMessage["tone"], text: string) => {
    if (!text) return;
    const id = Date.now() + Math.random();
    setItems((prev) => [...prev.slice(-3), { id, tone, text }]);
    setTimeout(() => {
      setItems((prev) => prev.filter((it) => it.id !== id));
    }, 5200);
  }, []);

  const dismiss = useCallback((id: number) => {
    setItems((prev) => prev.filter((it) => it.id !== id));
  }, []);

  return (
    <ToastContext.Provider value={{ push }}>
      {children}
      <div
        aria-live="polite"
        className="pointer-events-none fixed right-4 bottom-4 z-50 flex w-[min(24rem,calc(100vw-2rem))] flex-col gap-2"
      >
        {items.map((item) => {
          const styles =
            item.tone === "success"
              ? "border-emerald-200 bg-white/95 text-slate-900 dark:border-emerald-500/30 dark:bg-[#101925]/95 dark:text-slate-100"
              : item.tone === "warn"
                ? "border-amber-200 bg-white/95 text-slate-900 dark:border-amber-500/30 dark:bg-[#191610]/95 dark:text-slate-100"
                : "border-rose-200 bg-white/95 text-slate-900 dark:border-rose-500/30 dark:bg-[#1c1014]/95 dark:text-slate-100";
          const Icon =
            item.tone === "success"
              ? CheckCircle2
              : item.tone === "warn"
                ? AlertTriangle
                : XCircle;
          const iconColor =
            item.tone === "success"
              ? "text-emerald-600 dark:text-emerald-400"
              : item.tone === "warn"
                ? "text-amber-600 dark:text-amber-400"
                : "text-rose-600 dark:text-rose-400";
          return (
            <div
              key={item.id}
              className={cn(
                "pointer-events-auto animate-fade-up flex items-start gap-3 rounded-xl border p-3.5 shadow-lg backdrop-blur-md",
                styles
              )}
            >
              <Icon className={cn("mt-0.5 h-4 w-4 shrink-0", iconColor)} />
              <p className="min-w-0 flex-1 text-sm leading-snug break-words">{item.text}</p>
              <button
                type="button"
                onClick={() => dismiss(item.id)}
                className="rounded p-0.5 text-slate-400 hover:bg-slate-100 hover:text-slate-600 dark:hover:bg-white/10 dark:hover:text-slate-200 cursor-pointer"
                aria-label="关闭通知"
              >
                <X className="h-3.5 w-3.5" />
              </button>
            </div>
          );
        })}
      </div>
    </ToastContext.Provider>
  );
}

/* ---- Confirm Modal ---- */
export function ConfirmModal({
  open,
  title,
  description,
  confirmLabel = "确认执行",
  danger = false,
  loading = false,
  onCancel,
  onConfirm,
}: {
  open: boolean;
  title: string;
  description: string;
  confirmLabel?: string;
  danger?: boolean;
  loading?: boolean;
  onCancel: () => void;
  onConfirm: () => void;
}) {
  useEffect(() => {
    if (!open) return;
    const onKey = (e: KeyboardEvent) => {
      if (e.key === "Escape" && !loading) onCancel();
    };
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, [open, loading, onCancel]);

  if (!open) return null;
  return (
    <div
      className="fixed inset-0 z-50 flex items-center justify-center bg-slate-950/55 p-4 backdrop-blur-xs"
      onClick={(e) => {
        if (e.target === e.currentTarget && !loading) onCancel();
      }}
    >
      <div
        role="dialog"
        aria-modal="true"
        className="animate-fade-up w-full max-w-md rounded-2xl border border-slate-200 bg-white p-6 shadow-2xl dark:border-white/12 dark:bg-[#111726]"
      >
        <h3 className="text-base font-semibold text-slate-900 dark:text-white">{title}</h3>
        <p className="mt-2 text-sm leading-relaxed text-slate-600 dark:text-slate-300">
          {description}
        </p>
        <div className="mt-6 flex items-center justify-end gap-2.5">
          <Button variant="outline" onClick={onCancel} disabled={loading}>
            取消
          </Button>
          <Button variant={danger ? "danger" : "primary"} onClick={onConfirm} loading={loading}>
            {confirmLabel}
          </Button>
        </div>
      </div>
    </div>
  );
}
