import React, { useEffect, useState, useSyncExternalStore } from "react";
import { clsx, type ClassValue } from "clsx";
import { twMerge } from "tailwind-merge";
import { AlertCircle, AlertTriangle, Check, CheckCircle2, ChevronDown, Copy, Loader2, Moon, Sun, X } from "lucide-react";
import { copyText } from "../lib/api";
import { useTheme } from "../lib/theme";

export const cn = (...inputs: ClassValue[]) => twMerge(clsx(inputs));

type ToastTone = "success" | "error" | "warning";
interface ToastItem { id: number; tone: ToastTone; text: string }
const toastListeners = new Set<() => void>();
let toastSeq = 0;
let toastQueue: ToastItem[] = [];

function subscribeToasts(onChange: () => void) {
  toastListeners.add(onChange);
  return () => { toastListeners.delete(onChange); };
}

function emitToast(tone: ToastTone, text: string) {
  const id = ++toastSeq;
  toastQueue = [...toastQueue.slice(-4), { id, tone, text }];
  toastListeners.forEach((fn) => fn());
  window.setTimeout(() => dismissToast(id), 3600);
}
function dismissToast(id: number) {
  toastQueue = toastQueue.filter((t) => t.id !== id);
  toastListeners.forEach((fn) => fn());
}
export const toast = {
  success: (text: string) => emitToast("success", text),
  error: (text: string) => emitToast("error", text),
  warning: (text: string) => emitToast("warning", text),
};

const TOAST_TONE: Record<ToastTone, [string, typeof CheckCircle2]> = {
  success: ["border-[#00b894]/35 bg-[#e6faf5] text-[#0b7a5a] dark:bg-[#0d2624] dark:text-[#4ef0d4]", CheckCircle2],
  warning: ["border-[#f5a623]/40 bg-[#fff7e6] text-[#7c4700] dark:bg-[#2a2112] dark:text-amber-200", AlertTriangle],
  error: ["border-destructive/35 bg-[#fff0f3] text-[#c01034] dark:bg-[#2a1219] dark:text-rose-200", AlertCircle],
};

export function Toaster() {
  const items = useSyncExternalStore(subscribeToasts, () => toastQueue);
  if (!items.length) return null;
  return (
    <div className="pointer-events-none fixed top-4 right-4 z-[60] flex w-80 max-w-[calc(100vw-2rem)] flex-col gap-2">
      {items.map((t) => {
        const [cls, Icon] = TOAST_TONE[t.tone];
        return (
          <div key={t.id} role="status" className={cn("animate-fade-up pointer-events-auto flex items-start gap-2 rounded-xl border px-3.5 py-2.5 text-xs font-medium shadow-lg", cls)}>
            <Icon className="mt-0.5 h-4 w-4 shrink-0" />
            <span className="min-w-0 flex-1 leading-relaxed">{t.text}</span>
            <button type="button" onClick={() => dismissToast(t.id)} className="opacity-65 hover:opacity-100 cursor-pointer" aria-label="关闭提示"><X className="h-3.5 w-3.5" /></button>
          </div>
        );
      })}
    </div>
  );
}

const BTN_VARIANT = {
  default: "bg-primary text-primary-foreground shadow-xs shadow-primary/25 hover:bg-[#5147f5] dark:hover:bg-[#8b85ff] active:scale-[0.99]",
  destructive: "bg-destructive text-destructive-foreground shadow-xs shadow-destructive/20 hover:bg-destructive/90 active:scale-[0.99]",
  outline: "border border-border bg-card text-foreground shadow-2xs hover:bg-muted/80 hover:border-slate-300 dark:hover:border-white/20",
  secondary: "bg-secondary text-secondary-foreground hover:bg-secondary/80",
  ghost: "text-muted-foreground hover:bg-muted hover:text-foreground",
  link: "text-primary underline-offset-4 hover:underline",
} as const;
const BTN_SIZE = {
  xs: "h-7 rounded-md px-2.5 text-xs", sm: "h-8 rounded-lg px-3 text-xs", default: "h-9 px-4 py-2 text-sm",
  lg: "h-11 rounded-xl px-5 text-sm font-semibold", icon: "h-9 w-9", "icon-sm": "h-8 w-8 rounded-lg",
} as const;

type ButtonVariant = keyof typeof BTN_VARIANT;
type ButtonSize = keyof typeof BTN_SIZE;

export const buttonClass = (variant: ButtonVariant = "default", size: ButtonSize = "default", className?: string) =>
  cn("inline-flex items-center justify-center gap-2 whitespace-nowrap rounded-lg text-sm font-medium transition-all duration-150 focus-visible:outline-none focus-visible:ring-3 focus-visible:ring-primary/25 disabled:pointer-events-none disabled:opacity-50 [&_svg]:pointer-events-none [&_svg]:shrink-0 cursor-pointer select-none", BTN_VARIANT[variant], BTN_SIZE[size], className);

export function Button({ className, variant = "default", size = "default", loading, disabled, children, type = "button", ...props }: React.ButtonHTMLAttributes<HTMLButtonElement> & { variant?: ButtonVariant; size?: ButtonSize; loading?: boolean }) {
  return (
    <button type={type} className={buttonClass(variant, size, className)} disabled={disabled || loading} {...props}>
      {loading && <Loader2 className="h-3.5 w-3.5 animate-spin" />}{children}
    </button>
  );
}

const BADGE_STYLE = {
  default: ["bg-primary/10 text-primary ring-primary/20 dark:bg-primary/18 dark:text-[#b4b0ff] dark:ring-primary/30", "bg-primary"],
  secondary: ["bg-secondary text-muted-foreground ring-border dark:bg-white/8 dark:text-slate-300 dark:ring-white/12", "bg-muted-foreground"],
  outline: ["bg-transparent text-foreground ring-border", "bg-foreground"],
  success: ["bg-[#e6faf5] text-[#0b7a5a] ring-[#00b894]/25 dark:bg-[#00d4b6]/12 dark:text-[#4ef0d4] dark:ring-[#00d4b6]/25", "bg-[#00b894] dark:bg-[#00d4b6]"],
  info: ["bg-[#ebf5ff] text-[#005bb5] ring-[#0073e6]/20 dark:bg-sky-500/14 dark:text-sky-300 dark:ring-sky-400/25", "bg-[#0073e6] dark:bg-sky-400"],
  warning: ["bg-[#fff7e6] text-[#9a5b00] ring-[#f5a623]/30 dark:bg-amber-500/14 dark:text-amber-300 dark:ring-amber-400/25", "bg-[#f5a623] dark:bg-amber-400"],
  destructive: ["bg-[#fff0f3] text-[#c01034] ring-[#df1b41]/25 dark:bg-rose-500/14 dark:text-rose-300 dark:ring-rose-400/25", "bg-[#df1b41] dark:bg-rose-400"],
} as const;
type BadgeVariant = keyof typeof BADGE_STYLE;

export function Badge({ className, variant = "secondary", dot, pulse, children, ...props }: React.HTMLAttributes<HTMLSpanElement> & { variant?: BadgeVariant; dot?: boolean; pulse?: boolean }) {
  const [tone, dotColor] = BADGE_STYLE[variant];
  return (
    <span className={cn("inline-flex items-center gap-1.5 rounded-full px-2.5 py-0.5 text-xs font-medium whitespace-nowrap ring-1 ring-inset transition-colors", tone, className)} {...props}>
      {dot && <span className={cn("h-1.5 w-1.5 rounded-full", dotColor, pulse && "animate-pulse")} />}{children}
    </span>
  );
}

export const Card = ({ className, ...props }: React.HTMLAttributes<HTMLDivElement>) => <div className={cn("stripe-card rounded-xl border border-border bg-card text-card-foreground", className)} {...props} />;
export const CardHeader = ({ className, ...props }: React.HTMLAttributes<HTMLDivElement>) => <div className={cn("flex flex-col space-y-1 p-5", className)} {...props} />;
export const CardTitle = ({ className, ...props }: React.HTMLAttributes<HTMLHeadingElement>) => <h3 className={cn("text-sm font-semibold leading-none tracking-tight text-foreground", className)} {...props} />;
export const CardDescription = ({ className, ...props }: React.HTMLAttributes<HTMLParagraphElement>) => <p className={cn("text-xs text-muted-foreground leading-relaxed", className)} {...props} />;
export const CardContent = ({ className, ...props }: React.HTMLAttributes<HTMLDivElement>) => <div className={cn("p-5 pt-0", className)} {...props} />;

const INPUT_CLS = "flex w-full rounded-lg border border-input bg-card px-3 text-sm text-foreground shadow-2xs transition-colors placeholder:text-muted-foreground/70 focus-visible:border-primary focus-visible:outline-none focus-visible:ring-3 focus-visible:ring-primary/20 disabled:cursor-not-allowed disabled:opacity-50";
export const Input = ({ className, ...props }: React.InputHTMLAttributes<HTMLInputElement>) => <input className={cn(INPUT_CLS, "h-9 py-1.5", className)} {...props} />;
export const Textarea = ({ className, ...props }: React.TextareaHTMLAttributes<HTMLTextAreaElement>) => <textarea className={cn(INPUT_CLS, "min-h-[80px] py-2", className)} {...props} />;
export const Label = ({ className, ...props }: React.LabelHTMLAttributes<HTMLLabelElement>) => <label className={cn("text-xs font-medium leading-none text-foreground/90", className)} {...props} />;
export const Separator = ({ className, ...props }: React.HTMLAttributes<HTMLDivElement>) => <div role="separator" className={cn("h-px w-full shrink-0 bg-border", className)} {...props} />;

export function Select({ className, children, ...props }: React.SelectHTMLAttributes<HTMLSelectElement>) {
  return (
    <div className="relative">
      <select className={cn(INPUT_CLS, "h-9 appearance-none pr-8 py-1.5 cursor-pointer", className)} {...props}>{children}</select>
      <ChevronDown className="pointer-events-none absolute top-1/2 right-2.5 h-4 w-4 -translate-y-1/2 text-muted-foreground" />
    </div>
  );
}

export function Switch({ checked, onCheckedChange, className, "aria-label": ariaLabel }: { checked: boolean; onCheckedChange: (v: boolean) => void; className?: string; "aria-label"?: string }) {
  return (
    <button type="button" role="switch" aria-checked={checked} aria-label={ariaLabel} onClick={() => onCheckedChange(!checked)}
      className={cn("inline-flex h-5 w-9 shrink-0 cursor-pointer items-center rounded-full border-2 border-transparent transition-colors focus-visible:outline-none focus-visible:ring-3 focus-visible:ring-primary/25", checked ? "bg-primary" : "bg-input", className)}>
      <span className={cn("pointer-events-none block h-4 w-4 rounded-full bg-white shadow-sm transition-transform", checked ? "translate-x-4" : "translate-x-0")} />
    </button>
  );
}

export function Field({ label, hint, htmlFor, className, children }: { label: string; hint?: string; htmlFor?: string; className?: string; children: React.ReactNode }) {
  return (
    <div className={cn("space-y-1.5", className)}>
      <Label htmlFor={htmlFor}>{label}</Label>{children}
      {hint && <p className="text-[11px] text-muted-foreground">{hint}</p>}
    </div>
  );
}

export function Notice({ tone = "warning", icon, action, className, children }: { tone?: "warning" | "danger"; icon?: React.ReactNode; action?: React.ReactNode; className?: string; children: React.ReactNode }) {
  const cls = tone === "danger"
    ? "border-destructive/25 bg-[#fff0f3] text-[#c01034] dark:bg-rose-500/12 dark:text-rose-200"
    : "border-[#f5a623]/35 bg-[#fff7e6] text-[#7c4700] dark:border-amber-500/25 dark:bg-amber-500/10 dark:text-amber-200";
  const DefaultIcon = tone === "danger" ? AlertCircle : AlertTriangle;
  return (
    <div role={tone === "danger" ? "alert" : undefined} className={cn("flex flex-wrap items-center justify-between gap-3 rounded-xl border px-4 py-3 text-xs", cls, className)}>
      <div className="flex min-w-0 flex-1 items-start gap-2.5 leading-relaxed">
        {icon || <DefaultIcon className={cn("mt-0.5 h-4 w-4 shrink-0", tone === "warning" && "text-[#d97706] dark:text-amber-400")} />}
        <div className="min-w-0 flex-1">{children}</div>
      </div>
      {action}
    </div>
  );
}

export const Table = ({ className, ...props }: React.TableHTMLAttributes<HTMLTableElement>) => <div className="relative w-full overflow-x-auto"><table className={cn("w-full caption-bottom text-sm", className)} {...props} /></div>;
export const TableHeader = ({ className, ...props }: React.HTMLAttributes<HTMLTableSectionElement>) => <thead className={cn("[&_tr]:border-b bg-muted/55", className)} {...props} />;
export const TableBody = ({ className, ...props }: React.HTMLAttributes<HTMLTableSectionElement>) => <tbody className={cn("[&_tr:last-child]:border-0", className)} {...props} />;
export const TableRow = ({ className, ...props }: React.HTMLAttributes<HTMLTableRowElement>) => <tr className={cn("border-b border-border transition-colors hover:bg-muted/50", className)} {...props} />;
export const TableHead = ({ className, ...props }: React.ThHTMLAttributes<HTMLTableCellElement>) => <th className={cn("h-10 px-4 text-left align-middle text-[11px] font-semibold tracking-wider text-muted-foreground uppercase", className)} {...props} />;
export const TableCell = ({ className, ...props }: React.TdHTMLAttributes<HTMLTableCellElement>) => <td className={cn("px-4 py-3 align-middle", className)} {...props} />;

export function BrandMark({ className = "w-7 h-7" }: { className?: string }) {
  return (
    <svg viewBox="0 0 36 36" fill="none" className={className} aria-hidden="true">
      <rect width="36" height="36" rx="10" fill="currentColor" />
      <path fill="#ffffff" d="M10.5 10h3.3v12.2h6.4v3.3h-9.7V10Z" />
      <rect x="17.2" y="10" width="8.8" height="3.3" rx="1" fill="#ffffff" />
      <rect x="17.2" y="16.2" width="8.8" height="3.3" rx="1" fill="#ffffff" />
      <rect x="22.7" y="22.2" width="3.3" height="3.3" rx="1" fill="#00D4B6" />
    </svg>
  );
}

export function ThemeToggle({ className }: { className?: string }) {
  const { theme, toggle } = useTheme();
  const label = theme === "dark" ? "切换浅色主题" : "切换深色主题";
  return (
    <Button variant="outline" size="icon" onClick={toggle} title={label} aria-label={label} className={cn("shrink-0", className)}>
      {theme === "dark" ? <Sun className="h-4 w-4" /> : <Moon className="h-4 w-4" />}
    </Button>
  );
}

export function CopyButton({ value, label = "复制", copiedLabel = "已复制", variant = "outline", size = "sm", className }: { value: string; label?: string; copiedLabel?: string; variant?: ButtonVariant; size?: ButtonSize; className?: string }) {
  const [copied, setCopied] = useState(false);
  const handleCopy = async () => {
    if (await copyText(value)) { setCopied(true); toast.success("已复制到剪贴板"); setTimeout(() => setCopied(false), 1600); }
    else toast.error("未能复制，请手动选中复制");
  };
  return (
    <Button variant={variant} size={size} onClick={handleCopy} className={cn("shrink-0", className)}>
      {copied ? <Check className="h-3.5 w-3.5" /> : <Copy className="h-3.5 w-3.5" />}<span>{copied ? copiedLabel : label}</span>
    </Button>
  );
}

const ORDER_BADGES: Record<string, { v: BadgeVariant; label: string; dot?: boolean; pulse?: boolean }> = {
  PAID: { v: "success", label: "已核销", dot: true }, READY: { v: "info", label: "待核销", dot: true, pulse: true },
  PENDING: { v: "warning", label: "待选方式", dot: true }, EXPIRED: { v: "secondary", label: "已过期" }, CANCELED: { v: "destructive", label: "已取消" },
};
export const OrderStatusBadge = ({ status }: { status: string }) => {
  const cfg = ORDER_BADGES[status];
  return <Badge variant={cfg?.v || "secondary"} dot={cfg?.dot} pulse={cfg?.pulse}>{cfg?.label || status}</Badge>;
};

export function PageHeader({ title, desc, right }: { title: string; desc?: string; right?: React.ReactNode }) {
  return (
    <div className="flex flex-wrap items-end justify-between gap-4">
      <div>
        <h1 className="text-2xl font-bold tracking-tight text-foreground">{title}</h1>
        {desc && <p className="mt-1 text-sm text-muted-foreground">{desc}</p>}
      </div>
      {right}
    </div>
  );
}

export function CopyBox({ label, value, desc, className, btnVariant = "ghost" }: { label: string; value: string; desc?: string; className?: string; btnVariant?: ButtonVariant }) {
  return (
    <div className={cn("rounded-lg border border-border bg-muted/40 px-3.5 py-2.5", className)}>
      <div className="flex items-center justify-between gap-2">
        <span className="text-[11px] font-medium text-muted-foreground">{label}</span>
        <CopyButton value={value} size="xs" variant={btnVariant} />
      </div>
      <div className="mt-1 truncate font-mono-num text-xs font-semibold text-foreground select-all">{value}</div>
      {desc && <div className="mt-1 text-[11px] text-muted-foreground">{desc}</div>}
    </div>
  );
}

export function EmptyBox({ text, action, className }: { text: string; action?: React.ReactNode; className?: string }) {
  return (
    <div className={cn("px-6 py-12 text-center text-sm text-muted-foreground", className)}>
      <p>{text}</p>{action && <div className="mt-3">{action}</div>}
    </div>
  );
}

export function ConfirmDialog({ open, title, description, confirmLabel = "确认执行", danger = false, loading = false, onOpenChange, onConfirm }: {
  open: boolean; title: string; description: string; confirmLabel?: string; danger?: boolean; loading?: boolean;
  onOpenChange: (open: boolean) => void; onConfirm: () => void;
}) {
  useEffect(() => {
    if (!open) return;
    const onKey = (e: KeyboardEvent) => { if (e.key === "Escape" && !loading) onOpenChange(false); };
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, [open, loading, onOpenChange]);
  if (!open) return null;
  return (
    <div role="alertdialog" aria-modal="true" className="animate-radix-overlay fixed inset-0 z-50 flex items-center justify-center bg-[#0a2540]/50 p-4 backdrop-blur-xs" onClick={(e) => { if (e.target === e.currentTarget && !loading) onOpenChange(false); }}>
      <div className="animate-radix-content w-full max-w-md rounded-2xl border border-border bg-card p-6 shadow-2xl">
        <h3 className="text-base font-semibold text-foreground">{title}</h3>
        <p className="mt-2 text-xs leading-relaxed text-muted-foreground">{description}</p>
        <div className="mt-5 flex flex-col-reverse gap-2 sm:flex-row sm:justify-end">
          <Button variant="outline" disabled={loading} onClick={() => onOpenChange(false)}>取消</Button>
          <Button variant={danger ? "destructive" : "default"} loading={loading} onClick={onConfirm}>{confirmLabel}</Button>
        </div>
      </div>
    </div>
  );
}
