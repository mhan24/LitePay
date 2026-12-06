import React, { useState } from "react";
import { Check, Copy, Moon, Sun } from "lucide-react";
import { toast } from "sonner";
import { copyText } from "../../lib/api";
import { useTheme } from "../../lib/theme";
import { cn } from "../../lib/utils";
import { Button, type ButtonProps } from "./button";
import { Badge } from "./badge";
import {
  AlertDialog,
  AlertDialogCancel,
  AlertDialogContent,
  AlertDialogDescription,
  AlertDialogFooter,
  AlertDialogHeader,
  AlertDialogTitle,
} from "./alert-dialog";
import { Tooltip, TooltipContent, TooltipTrigger } from "./tooltip";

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
    <Tooltip>
      <TooltipTrigger asChild>
        <Button
          type="button"
          variant="outline"
          size="icon"
          onClick={toggle}
          aria-label={label}
          className={cn("shrink-0", className)}
        >
          {theme === "dark" ? <Sun className="h-4 w-4" /> : <Moon className="h-4 w-4" />}
        </Button>
      </TooltipTrigger>
      <TooltipContent>{label}</TooltipContent>
    </Tooltip>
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
  variant?: ButtonProps["variant"];
  size?: ButtonProps["size"];
  className?: string;
}) {
  const [copied, setCopied] = useState(false);

  const handleCopy = async () => {
    const ok = await copyText(value);
    if (ok) {
      setCopied(true);
      toast.success("已复制到剪贴板");
      setTimeout(() => setCopied(false), 1600);
    } else {
      toast.error("未能复制，请手动选中复制");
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

export function OrderStatusBadge({ status }: { status: string }) {
  switch (status) {
    case "PAID":
      return (
        <Badge variant="success" dot>
          已核销
        </Badge>
      );
    case "READY":
      return (
        <Badge variant="info" dot pulse>
          待核销
        </Badge>
      );
    case "PENDING":
      return (
        <Badge variant="warning" dot>
          待选方式
        </Badge>
      );
    case "EXPIRED":
      return <Badge variant="secondary">已过期</Badge>;
    case "CANCELED":
      return <Badge variant="destructive">已取消</Badge>;
    default:
      return <Badge variant="secondary">{status}</Badge>;
  }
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
  return (
    <AlertDialog open={open} onOpenChange={(next) => !loading && onOpenChange(next)}>
      <AlertDialogContent>
        <AlertDialogHeader>
          <AlertDialogTitle>{title}</AlertDialogTitle>
          <AlertDialogDescription>{description}</AlertDialogDescription>
        </AlertDialogHeader>
        <AlertDialogFooter>
          <AlertDialogCancel disabled={loading}>取消</AlertDialogCancel>
          <Button
            type="button"
            variant={danger ? "destructive" : "default"}
            loading={loading}
            onClick={onConfirm}
          >
            {confirmLabel}
          </Button>
        </AlertDialogFooter>
      </AlertDialogContent>
    </AlertDialog>
  );
}
