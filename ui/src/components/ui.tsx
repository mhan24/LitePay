import React, { useEffect, useState, useSyncExternalStore } from "react";
import { CircleAlert, TriangleAlert, CircleCheck, Copy, Globe, Moon, Sun, CircleX, Inbox, ChevronDown } from "kubai-icons-react/line";
import { copyText } from "../lib/api";
import { useLang, useT } from "../lib/i18n";
import { useTheme } from "../lib/theme";

export const cn = (...classes: (string | undefined)[]) => classes.filter(Boolean).join(" ");

type ToastTone = "success" | "error" | "warning";
interface ToastItem {
  id: number;
  tone: ToastTone;
  text: string;
}
const toastListeners = new Set<() => void>();
let toastSeq = 0;
let toastQueue: ToastItem[] = [];

function subscribeToasts(onChange: () => void) {
  toastListeners.add(onChange);
  return () => {
    toastListeners.delete(onChange);
  };
}

function emitToast(tone: ToastTone, text: string) {
  const id = ++toastSeq;
  toastQueue = [...toastQueue.slice(-2), { id, tone, text }];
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

const feedback = { success: CircleCheck, warning: TriangleAlert, error: CircleAlert };
export function Toaster() {
  const items = useSyncExternalStore(subscribeToasts, () => toastQueue);
  return (
    <div className="messages" aria-live="polite">
      {items.map((t) => {
        const Icon = feedback[t.tone];
        return (
          <div className="message" data-tone={t.tone} role="status" key={t.id}>
            <Icon size={18} strokeWidth={1.85} trigger="none" />
            <span>{t.text}</span>
            <button type="button" onClick={() => dismissToast(t.id)} aria-label="关闭提示">
              <CircleX size={16} strokeWidth={1.85} trigger="none" />
            </button>
          </div>
        );
      })}
    </div>
  );
}

type ButtonVariant = "default" | "outline" | "destructive" | "ghost" | "link" | "secondary";
type ButtonSize = "xs" | "sm" | "default" | "lg" | "icon" | "icon-sm";
export const buttonClass = (variant: ButtonVariant = "default", size: ButtonSize = "default", extra?: string) =>
  cn("btn", "btn-" + variant, "size-" + size, extra);
export function Button({
  className,
  variant = "default",
  size = "default",
  loading,
  disabled,
  children,
  type = "button",
  ...props
}: React.ButtonHTMLAttributes<HTMLButtonElement> & { variant?: ButtonVariant; size?: ButtonSize; loading?: boolean }) {
  return (
    <button
      data-kubai-trigger=""
      type={type}
      className={buttonClass(variant, size, className)}
      aria-busy={loading || undefined}
      disabled={disabled || loading}
      {...props}
    >
      {children}
    </button>
  );
}
type BadgeVariant = "default" | "secondary" | "outline" | "success" | "info" | "warning" | "destructive";
export function Badge({
  className,
  variant = "secondary",
  dot,
  children,
  ...props
}: React.HTMLAttributes<HTMLSpanElement> & { variant?: BadgeVariant; dot?: boolean }) {
  return (
    <span className={cn("tag", className)} data-tone={variant} {...props}>
      {dot && <i aria-hidden="true" />}
      {children}
    </span>
  );
}

export const Card = ({ className, ...props }: React.HTMLAttributes<HTMLDivElement>) => <div className={cn("panel", className)} {...props} />;
export const CardHeader = ({ className, ...props }: React.HTMLAttributes<HTMLDivElement>) => (
  <div className={cn("panel-top", className)} {...props} />
);
export const CardTitle = ({ className, ...props }: React.HTMLAttributes<HTMLHeadingElement>) => (
  <h3 className={cn("panel-title", className)} {...props} />
);
export const CardDescription = ({ className, ...props }: React.HTMLAttributes<HTMLParagraphElement>) => (
  <p className={cn("caption", className)} {...props} />
);
export const CardContent = ({ className, ...props }: React.HTMLAttributes<HTMLDivElement>) => (
  <div className={cn("panel-body", className)} {...props} />
);
export const Input = ({ className, ...props }: React.InputHTMLAttributes<HTMLInputElement>) => (
  <input className={cn("control", className)} {...props} />
);
export const Textarea = ({ className, ...props }: React.TextareaHTMLAttributes<HTMLTextAreaElement>) => (
  <textarea className={cn("control multiline", className)} {...props} />
);
export const Label = ({ className, ...props }: React.LabelHTMLAttributes<HTMLLabelElement>) => (
  <label className={cn("field-label", className)} {...props} />
);
export const Separator = ({ className, ...props }: React.HTMLAttributes<HTMLDivElement>) => (
  <div role="separator" className={cn("rule", className)} {...props} />
);
export const Table = ({ className, ...props }: React.TableHTMLAttributes<HTMLTableElement>) => (
  <div className="data-scroll">
    <table className={cn("ledger", className)} {...props} />
  </div>
);
export const TableHeader = ({ className, ...props }: React.HTMLAttributes<HTMLTableSectionElement>) => <thead className={className} {...props} />;
export const TableBody = ({ className, ...props }: React.HTMLAttributes<HTMLTableSectionElement>) => <tbody className={className} {...props} />;
export const TableRow = ({ className, ...props }: React.HTMLAttributes<HTMLTableRowElement>) => <tr className={className} {...props} />;
export const TableHead = ({ className, ...props }: React.ThHTMLAttributes<HTMLTableCellElement>) => <th className={className} {...props} />;
export const TableCell = ({ className, ...props }: React.TdHTMLAttributes<HTMLTableCellElement>) => <td className={className} {...props} />;

export function Select({ className, children, ...props }: React.SelectHTMLAttributes<HTMLSelectElement>) {
  return (
    <div className="select-wrap">
      <select className={cn("control", className)} {...props}>
        {children}
      </select>
      <ChevronDown size={15} strokeWidth={1.85} trigger="none" />
    </div>
  );
}
export function Switch({
  checked,
  onCheckedChange,
  className,
  "aria-label": ariaLabel,
}: {
  checked: boolean;
  onCheckedChange: (v: boolean) => void;
  className?: string;
  "aria-label"?: string;
}) {
  return (
    <button
      role="switch"
      type="button"
      aria-checked={checked}
      aria-label={ariaLabel}
      onClick={() => onCheckedChange(!checked)}
      className={cn("switch", className)}
    >
      <span />
    </button>
  );
}
export function Field({
  label,
  hint,
  htmlFor,
  className,
  children,
}: {
  label: string;
  hint?: string;
  htmlFor?: string;
  className?: string;
  children: React.ReactNode;
}) {
  const id = React.useId();
  const target = htmlFor || (React.isValidElement<{ id?: string }>(children) && children.props.id) || id;
  const control =
    React.isValidElement<{ id?: string }>(children) && [Input, Textarea, Select].includes(children.type as typeof Input)
      ? React.cloneElement(children, { id: target })
      : children;
  return (
    <div className={cn("field", className)}>
      <Label htmlFor={target}>{label}</Label>
      {control}
      {hint && <p className="caption">{hint}</p>}
    </div>
  );
}
export function Notice({
  tone = "warning",
  icon,
  action,
  className,
  children,
}: {
  tone?: "warning" | "danger";
  icon?: React.ReactNode;
  action?: React.ReactNode;
  className?: string;
  children: React.ReactNode;
}) {
  return (
    <div role={tone === "danger" ? "alert" : undefined} className={cn("notice", className)} data-tone={tone}>
      {icon || (tone === "danger" ? <CircleAlert size={18} strokeWidth={1.85} trigger="none" /> : <TriangleAlert size={18} strokeWidth={1.85} trigger="none" />)}
      <div>{children}</div>
      {action}
    </div>
  );
}

export function BrandMark({ className }: { className?: string }) {
  return (
    <span className={cn("brand-badge", className)} aria-hidden="true">
      <svg viewBox="0 0 40 36" fill="currentColor">
        <path d="M13 2H24L11 34H0Z" />
        <path d="M27 2H38L29 24H18Z" opacity=".6" />
        <path d="M17 26H39L35 34H14Z" />
      </svg>
    </span>
  );
}
export function Wordmark() {
  return (
    <span className="wordmark">
      <BrandMark />
      <span>LitePay</span>
    </span>
  );
}
export function ThemeToggle({ className }: { className?: string }) {
  const { theme, toggle } = useTheme();
  const t = useT();
  const label = theme === "dark" ? t("switchToLight") : t("switchToDark");
  return (
    <Button variant="ghost" size="icon-sm" onClick={toggle} title={label} aria-label={label} className={cn("shrink-0", className)}>
      {theme === "dark" ? <Sun size={17} strokeWidth={1.85} trigger="auto" /> : <Moon size={17} strokeWidth={1.85} trigger="auto" />}
    </Button>
  );
}

export function DisplayControls({ className }: { className?: string }) {
  const { toggle: toggleLang } = useLang();
  const t = useT();
  return (
    <div className={cn("display-tools", className)}>
      <Button variant="ghost" size="sm" onClick={toggleLang}>
        <Globe size={15} strokeWidth={1.85} trigger="auto" />
        <span>{t("langSwitch")}</span>
      </Button>
      <ThemeToggle />
    </div>
  );
}

export function CopyButton({
  value,
  label = "复制",
  copiedLabel = "已复制",
  variant = "outline",
  size = "sm",
  className,
}: {
  value: string;
  label?: string;
  copiedLabel?: string;
  variant?: ButtonVariant;
  size?: ButtonSize;
  className?: string;
}) {
  const [copied, setCopied] = useState(false);
  useEffect(() => {
    if (!copied) return;
    const timer = window.setTimeout(() => setCopied(false), 1600);
    return () => window.clearTimeout(timer);
  }, [copied]);
  const handleCopy = async () => {
    if (await copyText(value)) setCopied(true);
    else toast.error("未能复制，请手动选中复制");
  };
  return (
    <Button variant={variant} size={size} className={cn("copy", className)} onClick={handleCopy}>
      {copied ? <CircleCheck size={15} strokeWidth={1.85} trigger="none" /> : <Copy size={15} strokeWidth={1.85} trigger="auto" />}
      <span className="copy-label" aria-live="polite">
        <span style={{ visibility: copied ? "hidden" : "visible" }}>{label}</span>
        {copied && <span>{copiedLabel}</span>}
      </span>
    </Button>
  );
}
const ORDER_BADGES: Record<string, { v: BadgeVariant; label: string; dot?: boolean }> = {
  PAID: { v: "success", label: "已核销", dot: true },
  READY: { v: "info", label: "待核销", dot: true },
  PENDING: { v: "warning", label: "待选方式", dot: true },
  EXPIRED: { v: "secondary", label: "已过期" },
  CANCELED: { v: "destructive", label: "已取消" },
};
export const OrderStatusBadge = ({ status }: { status: string }) => {
  const cfg = ORDER_BADGES[status];
  return (
    <Badge variant={cfg?.v || "secondary"} dot={cfg?.dot}>
      {cfg?.label || status}
    </Badge>
  );
};

export function PageHeader({ title, desc, right }: { title: string; desc?: string; right?: React.ReactNode }) {
  return (
    <header className="page-heading">
      <div>
        <h1>{title}</h1>
        {desc && <p>{desc}</p>}
      </div>
      {right}
    </header>
  );
}
export function CopyBox({
  label,
  value,
  desc,
  className,
  btnVariant = "outline",
}: {
  label: string;
  value: string;
  desc?: string;
  className?: string;
  btnVariant?: ButtonVariant;
}) {
  return (
    <div className={cn("copy-row", className)}>
      <div>
        <span>{label}</span>
        <strong>{value}</strong>
        {desc && <p>{desc}</p>}
      </div>
      <CopyButton value={value} size="xs" variant={btnVariant} />
    </div>
  );
}
export function EmptyBox({ text, action, className }: { text: string; action?: React.ReactNode; className?: string }) {
  return (
    <div className={cn("empty", className)}>
      <span className="empty-icon-box" aria-hidden="true">
        <Inbox size={22} strokeWidth={1.85} trigger="none" />
      </span>
      <p>{text}</p>
      {action}
    </div>
  );
}
export function ConfirmDialog({
  open,
  title,
  description,
  confirmLabel = "确认执行",
  danger = false,
  loading = false,
  onOpenChange,
  onConfirm,
}: {
  open: boolean;
  title: string;
  description: string;
  confirmLabel?: string;
  danger?: boolean;
  loading?: boolean;
  onOpenChange: (open: boolean) => void;
  onConfirm: () => void;
}) {
  const ref = React.useRef<HTMLDialogElement>(null);
  const id = React.useId();
  useEffect(() => {
    const node = ref.current!;
    if (open) node.showModal();
    return () => node.close();
  }, [open]);
  return (
    <dialog
      ref={ref}
      role="alertdialog"
      aria-labelledby={id}
      aria-describedby={id + "-desc"}
      className="confirm"
      onCancel={(e) => {
        e.preventDefault();
        if (!loading) onOpenChange(false);
      }}
      onClick={(e) => {
        if (e.target === e.currentTarget && !loading) onOpenChange(false);
      }}
    >
      {open && (
        <div>
          <h3 id={id}>{title}</h3>
          <p id={id + "-desc"}>{description}</p>
          <footer>
            <Button variant="outline" disabled={loading} onClick={() => onOpenChange(false)}>
              取消
            </Button>
            <Button variant={danger ? "destructive" : "default"} loading={loading} onClick={onConfirm}>
              {confirmLabel}
            </Button>
          </footer>
        </div>
      )}
    </dialog>
  );
}
