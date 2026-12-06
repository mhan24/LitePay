import React, { useEffect, useState } from "react";
import {
  Activity,
  AlertTriangle,
  Link2,
  LogOut,
  Menu,
  ReceiptText,
  Settings2,
  ShieldAlert,
  User,
  X,
} from "lucide-react";
import { postForm } from "../lib/api";
import type { AdminBase } from "../lib/types";
import { BrandMark, Button, ThemeToggle, cn, useToast } from "./ui";

interface AdminShellProps {
  base: AdminBase;
  adminPath: string;
  navigating?: boolean;
  onNavigate: (url: string) => void;
  children: React.ReactNode;
}

export function AdminShell({
  base,
  adminPath,
  navigating = false,
  onNavigate,
  children,
}: AdminShellProps) {
  const [drawerOpen, setDrawerOpen] = useState(false);
  const [loggingOut, setLoggingOut] = useState(false);
  const toast = useToast();

  // Trigger toast when server passes a flash message (e.g., direct navigation with ?msg=...)
  useEffect(() => {
    if (!base.flash) return;
    const tone = !base.flash_ok ? "error" : base.flash_warn ? "warn" : "success";
    toast.push(tone, base.flash);
  }, [base.flash, base.flash_ok, base.flash_warn, toast]);

  const navItems = [
    {
      key: "dashboard",
      label: "收款概览",
      desc: "通道健康与实时流水",
      href: adminPath,
      icon: Activity,
    },
    {
      key: "orders",
      label: "订单管理",
      desc: "检索、核销与售后复核",
      href: `${adminPath}/orders`,
      icon: ReceiptText,
    },
    {
      key: "settings",
      label: "支付配置",
      desc: "交易所通道与风控规则",
      href: `${adminPath}/settings`,
      icon: Settings2,
    },
    {
      key: "integration",
      label: "商城接入",
      desc: "BEpusdt 接口与密钥",
      href: `${adminPath}/integration`,
      icon: Link2,
    },
  ];

  const handleLinkClick = (e: React.MouseEvent<HTMLAnchorElement>, href: string) => {
    if (e.metaKey || e.ctrlKey || e.shiftKey || e.altKey || e.button !== 0) return;
    e.preventDefault();
    setDrawerOpen(false);
    onNavigate(href);
  };

  const handleLogout = async () => {
    if (loggingOut) return;
    setLoggingOut(true);
    try {
      const res = await postForm(`${adminPath}/logout`, { csrf: base.csrf });
      if (res.data.redirect) {
        window.location.href = res.data.redirect;
      } else {
        window.location.href = `${adminPath}/login`;
      }
    } catch {
      toast.push("error", "退出登录失败，请刷新后重试");
      setLoggingOut(false);
    }
  };

  const sidebarContent = (
    <div className="flex h-full flex-col">
      {/* Brand header */}
      <div className="flex items-center justify-between px-5 pt-5 pb-4">
        <a
          href={adminPath}
          onClick={(e) => handleLinkClick(e, adminPath)}
          className="group flex items-center gap-2.5 text-slate-900 dark:text-white"
        >
          <span className="text-emerald-600 transition-transform duration-200 group-hover:scale-105 dark:text-emerald-400">
            <BrandMark className="h-8 w-8" />
          </span>
          <div className="min-w-0">
            <div className="flex items-center gap-1.5">
              <span className="text-base font-bold tracking-tight">LitePay</span>
              <span className="rounded-md bg-emerald-500/12 px-1.5 py-0.5 text-[10px] font-semibold tracking-wider text-emerald-700 uppercase dark:text-emerald-300">
                Gateway
              </span>
            </div>
            <p className="text-[11px] text-slate-500 dark:text-slate-400">交易所站内收款控制台</p>
          </div>
        </a>
        <button
          type="button"
          onClick={() => setDrawerOpen(false)}
          className="rounded-lg p-1.5 text-slate-400 hover:bg-slate-100 hover:text-slate-700 lg:hidden dark:hover:bg-white/10 dark:hover:text-white cursor-pointer"
          aria-label="关闭菜单"
        >
          <X className="h-5 w-5" />
        </button>
      </div>

      {/* Navigation */}
      <nav className="flex-1 space-y-1 px-3 py-3" aria-label="后台导航">
        {navItems.map((item) => {
          const active = base.active === item.key;
          const Icon = item.icon;
          return (
            <a
              key={item.key}
              href={item.href}
              onClick={(e) => handleLinkClick(e, item.href)}
              aria-current={active ? "page" : undefined}
              className={cn(
                "group relative flex items-center gap-3 rounded-xl px-3 py-2.5 transition-all duration-150",
                active
                  ? "bg-emerald-50/90 text-emerald-900 shadow-2xs ring-1 ring-emerald-600/15 dark:bg-emerald-500/14 dark:text-emerald-200 dark:ring-emerald-400/25"
                  : "text-slate-600 hover:bg-slate-100/80 hover:text-slate-900 dark:text-slate-400 dark:hover:bg-white/6 dark:hover:text-slate-100"
              )}
            >
              {active && (
                <span className="absolute top-2.5 bottom-2.5 left-0 w-1 rounded-r-full bg-emerald-600 dark:bg-emerald-400" />
              )}
              <span
                className={cn(
                  "flex h-8 w-8 shrink-0 items-center justify-center rounded-lg transition-colors",
                  active
                    ? "bg-emerald-600 text-white shadow-xs shadow-emerald-600/25 dark:bg-emerald-400 dark:text-slate-950"
                    : "bg-slate-100 text-slate-500 group-hover:bg-white group-hover:text-slate-800 dark:bg-white/6 dark:text-slate-400 dark:group-hover:bg-white/10 dark:group-hover:text-white"
                )}
              >
                <Icon className="h-4 w-4" />
              </span>
              <div className="min-w-0 flex-1">
                <div className="text-sm font-semibold leading-tight">{item.label}</div>
                <div
                  className={cn(
                    "mt-0.5 truncate text-[11px]",
                    active
                      ? "text-emerald-700/80 dark:text-emerald-300/75"
                      : "text-slate-400 dark:text-slate-500"
                  )}
                >
                  {item.desc}
                </div>
              </div>
            </a>
          );
        })}
      </nav>

      {/* Footer operator & controls */}
      <div className="border-t border-slate-200/80 p-3 dark:border-white/8">
        <div className="flex items-center justify-between gap-2 rounded-xl bg-slate-50/90 p-2.5 dark:bg-white/4">
          <div className="flex min-w-0 items-center gap-2.5">
            <div className="flex h-8 w-8 shrink-0 items-center justify-center rounded-lg bg-slate-200/80 text-slate-600 dark:bg-white/10 dark:text-slate-200">
              <User className="h-4 w-4" />
            </div>
            <div className="min-w-0">
              <div className="truncate text-xs font-semibold text-slate-800 dark:text-slate-100">
                {base.user || "admin"}
              </div>
              <div className="flex items-center gap-1 text-[11px] text-emerald-600 dark:text-emerald-400">
                <span className="h-1.5 w-1.5 rounded-full bg-emerald-500" />
                <span>会话已保护</span>
              </div>
            </div>
          </div>
          <div className="flex items-center gap-1">
            <ThemeToggle className="h-8 w-8" />
            <button
              type="button"
              onClick={handleLogout}
              disabled={loggingOut}
              title="退出登录"
              aria-label="退出登录"
              className="inline-flex h-8 w-8 items-center justify-center rounded-lg border border-slate-200/80 bg-white/80 text-slate-500 transition hover:border-rose-200 hover:bg-rose-50 hover:text-rose-600 dark:border-white/10 dark:bg-white/5 dark:text-slate-400 dark:hover:border-rose-500/30 dark:hover:bg-rose-500/15 dark:hover:text-rose-300 cursor-pointer"
            >
              <LogOut className="h-3.5 w-3.5" />
            </button>
          </div>
        </div>
      </div>
    </div>
  );

  return (
    <div className="ambient-canvas min-h-screen flex flex-col lg:flex-row">
      {/* Top progress bar during SPA navigation */}
      {navigating && (
        <div className="fixed inset-x-0 top-0 z-50 h-0.5 overflow-hidden bg-emerald-500/20">
          <div className="h-full w-1/2 animate-pulse bg-emerald-500" />
        </div>
      )}

      {/* Desktop Left Sidebar */}
      <aside className="hidden lg:flex lg:w-64 lg:shrink-0 lg:flex-col lg:sticky lg:top-0 lg:h-screen border-r border-slate-200/80 bg-white/85 backdrop-blur-xl dark:border-white/8 dark:bg-[#0b101b]/90">
        {sidebarContent}
      </aside>

      {/* Mobile Header */}
      <header className="sticky top-0 z-30 flex h-14 items-center justify-between border-b border-slate-200/80 bg-white/85 px-4 backdrop-blur-xl lg:hidden dark:border-white/8 dark:bg-[#0b101b]/90">
        <div className="flex items-center gap-2.5">
          <button
            type="button"
            onClick={() => setDrawerOpen(true)}
            className="inline-flex h-9 w-9 items-center justify-center rounded-lg border border-slate-200/80 bg-white text-slate-700 dark:border-white/10 dark:bg-white/5 dark:text-slate-200 cursor-pointer"
            aria-label="打开菜单"
          >
            <Menu className="h-4 w-4" />
          </button>
          <a
            href={adminPath}
            onClick={(e) => handleLinkClick(e, adminPath)}
            className="flex items-center gap-2 text-slate-900 dark:text-white"
          >
            <span className="text-emerald-600 dark:text-emerald-400">
              <BrandMark className="h-6 w-6" />
            </span>
            <span className="text-sm font-bold tracking-tight">LitePay</span>
          </a>
        </div>
        <div className="flex items-center gap-2">
          <ThemeToggle className="h-8 w-8" />
          <Button variant="outline" size="xs" onClick={handleLogout} loading={loggingOut}>
            退出
          </Button>
        </div>
      </header>

      {/* Mobile Slide-Over Drawer */}
      {drawerOpen && (
        <div
          className="fixed inset-0 z-40 flex lg:hidden bg-slate-950/50 backdrop-blur-xs"
          onClick={(e) => {
            if (e.target === e.currentTarget) setDrawerOpen(false);
          }}
        >
          <div className="w-72 max-w-[85vw] bg-white shadow-2xl dark:bg-[#0b101b]">
            {sidebarContent}
          </div>
        </div>
      )}

      {/* Main Content Workspace */}
      <main className="min-w-0 flex-1">
        <div className="mx-auto w-full max-w-[1320px] px-4 py-6 sm:px-6 lg:px-8 lg:py-8">
          {/* Proxy trust warning */}
          {base.proxy_warning && base.proxy_notice && (
            <div className="mb-5 flex items-start gap-3 rounded-xl border border-amber-200/90 bg-amber-50/90 px-4 py-3 text-sm text-amber-900 dark:border-amber-500/25 dark:bg-amber-500/10 dark:text-amber-200">
              <ShieldAlert className="mt-0.5 h-4 w-4 shrink-0 text-amber-600 dark:text-amber-400" />
              <div className="leading-relaxed">{base.proxy_notice}</div>
            </div>
          )}

          {/* Inline flash banner for error / warning visibility in page context as well */}
          {base.flash && !base.flash_ok && (
            <div className="mb-5 flex items-start gap-3 rounded-xl border border-rose-200 bg-rose-50/90 px-4 py-3 text-sm text-rose-800 dark:border-rose-500/25 dark:bg-rose-500/10 dark:text-rose-200">
              <AlertTriangle className="mt-0.5 h-4 w-4 shrink-0 text-rose-600 dark:text-rose-400" />
              <div className="leading-relaxed">{base.flash}</div>
            </div>
          )}

          <div className="animate-fade-up">{children}</div>
        </div>
      </main>
    </div>
  );
}
