import React, { useEffect, useRef, useState } from "react";
import { Activity, ChevronsUpDown, Link2, LogOut, Menu, Moon, ReceiptText, Settings2, ShieldAlert, Sun, User, UserCog, X } from "lucide-react";
import { toast } from "sonner";
import { navClick, postForm } from "../lib/api";
import { useTheme } from "../lib/theme";
import type { AdminBase } from "../lib/types";
import { cn } from "../lib/utils";
import { Badge, BrandMark, Button, Notice, Separator, ThemeToggle } from "./ui";

export function AdminShell({ base, adminPath, navigating = false, onNavigate, children }: {
  base: AdminBase; adminPath: string; navigating?: boolean; onNavigate: (url: string) => void; children: React.ReactNode;
}) {
  const [drawerOpen, setDrawerOpen] = useState(false);
  const [menuOpen, setMenuOpen] = useState(false);
  const [loggingOut, setLoggingOut] = useState(false);
  const menuRef = useRef<HTMLDivElement>(null);
  const { theme, toggle } = useTheme();

  useEffect(() => {
    if (!base.flash) return;
    if (!base.flash_ok) toast.error(base.flash);
    else if (base.flash_warn) toast.warning(base.flash);
    else toast.success(base.flash);
  }, [base.flash, base.flash_ok, base.flash_warn]);

  useEffect(() => {
    if (!menuOpen) return;
    const onDoc = (e: MouseEvent) => { if (menuRef.current && !menuRef.current.contains(e.target as Node)) setMenuOpen(false); };
    const onKey = (e: KeyboardEvent) => { if (e.key === "Escape") setMenuOpen(false); };
    document.addEventListener("mousedown", onDoc);
    window.addEventListener("keydown", onKey);
    return () => { document.removeEventListener("mousedown", onDoc); window.removeEventListener("keydown", onKey); };
  }, [menuOpen]);

  const navItems = [
    { key: "dashboard", label: "收款概览", href: adminPath, icon: Activity },
    { key: "orders", label: "订单管理", href: `${adminPath}/orders`, icon: ReceiptText },
    { key: "settings", label: "支付配置", href: `${adminPath}/settings`, icon: Settings2 },
    { key: "integration", label: "商城接入", href: `${adminPath}/integration`, icon: Link2 },
  ];

  const go = (e: React.MouseEvent<HTMLAnchorElement>, href: string) => {
    navClick(e, href, (u) => { setDrawerOpen(false); onNavigate(u); });
  };

  const handleLogout = async () => {
    if (loggingOut) return;
    setLoggingOut(true);
    try {
      const res = await postForm(`${adminPath}/logout`, { csrf: base.csrf });
      window.location.href = res.data.redirect || `${adminPath}/login`;
    } catch {
      toast.error("退出登录失败，请刷新重试");
      setLoggingOut(false);
    }
  };

  const sidebar = (
    <div className="flex h-full flex-col">
      <div className="flex items-center justify-between px-4 pt-5 pb-4">
        <a href={adminPath} onClick={(e) => go(e, adminPath)} className="group flex items-center gap-2.5 text-foreground no-underline">
          <BrandMark className="h-7 w-7 text-primary transition-transform duration-150 group-hover:scale-105" />
          <div className="min-w-0">
            <div className="flex items-center gap-1.5">
              <span className="text-sm font-bold tracking-tight">LitePay</span>
              <Badge variant="default" className="px-1.5 py-0 text-[10px] font-semibold">LIVE</Badge>
            </div>
            <p className="text-[11px] text-muted-foreground">支付网关控制台</p>
          </div>
        </a>
        <Button variant="ghost" size="icon-sm" onClick={() => setDrawerOpen(false)} className="lg:hidden" aria-label="关闭菜单">
          <X className="h-4 w-4" />
        </Button>
      </div>
      <Separator />
      <nav className="flex-1 space-y-1 px-3 py-4" aria-label="控制台导航">
        <div className="px-2.5 pb-1.5 text-[10px] font-semibold tracking-wider text-muted-foreground uppercase">工作台</div>
        {navItems.map(({ key, label, href, icon: Icon }) => {
          const active = base.active === key;
          return (
            <a
              key={key}
              href={href}
              onClick={(e) => go(e, href)}
              aria-current={active ? "page" : undefined}
              className={cn(
                "group relative flex items-center gap-2.5 rounded-lg px-2.5 py-2 text-sm font-medium transition-colors no-underline",
                active ? "bg-accent text-primary font-semibold" : "text-muted-foreground hover:bg-muted hover:text-foreground"
              )}
            >
              {active && <span className="absolute top-1.5 bottom-1.5 left-0 w-0.5 rounded-r-full bg-primary" />}
              <Icon className={cn("h-4 w-4 shrink-0", active ? "text-primary" : "text-muted-foreground group-hover:text-foreground")} />
              <span>{label}</span>
            </a>
          );
        })}
      </nav>
      <div ref={menuRef} className="relative border-t border-border p-3">
        {menuOpen && (
          <div className="animate-radix-content absolute right-3 bottom-16 left-3 z-50 rounded-xl border border-border bg-popover p-1.5 text-xs shadow-xl">
            <div className="px-2.5 py-1.5 font-semibold text-muted-foreground">管理员账户 · {base.user || "admin"}</div>
            <Separator className="my-1" />
            <button type="button" onClick={() => { setMenuOpen(false); setDrawerOpen(false); onNavigate(`${adminPath}/settings?view=account`); }} className="flex w-full items-center gap-2 rounded-lg px-2.5 py-2 text-left hover:bg-muted cursor-pointer">
              <UserCog className="h-3.5 w-3.5" /><span>账号密码与后台入口</span>
            </button>
            <button type="button" onClick={() => { setMenuOpen(false); toggle(); }} className="flex w-full items-center gap-2 rounded-lg px-2.5 py-2 text-left hover:bg-muted cursor-pointer">
              {theme === "dark" ? <Sun className="h-3.5 w-3.5" /> : <Moon className="h-3.5 w-3.5" />}
              <span>{theme === "dark" ? "切换浅色主题" : "切换深色主题"}</span>
            </button>
            <Separator className="my-1" />
            <button type="button" disabled={loggingOut} onClick={handleLogout} className="flex w-full items-center gap-2 rounded-lg px-2.5 py-2 text-left text-destructive hover:bg-destructive/10 cursor-pointer disabled:opacity-50">
              <LogOut className="h-3.5 w-3.5" /><span>退出登录</span>
            </button>
          </div>
        )}
        <button
          type="button"
          onClick={() => setMenuOpen((v) => !v)}
          className="flex w-full items-center justify-between gap-2 rounded-lg border border-border bg-muted/40 px-2.5 py-2 text-left transition hover:bg-muted cursor-pointer"
        >
          <div className="flex min-w-0 items-center gap-2.5">
            <div className="flex h-7 w-7 shrink-0 items-center justify-center rounded-md bg-primary/12 text-primary"><User className="h-3.5 w-3.5" /></div>
            <div className="min-w-0">
              <div className="truncate text-xs font-semibold text-foreground">{base.user || "admin"}</div>
              <div className="flex items-center gap-1 text-[10px] text-[#0b7a5a] dark:text-[#4ef0d4]">
                <span className="h-1.5 w-1.5 rounded-full bg-[#00b894]" /><span>会话已保护</span>
              </div>
            </div>
          </div>
          <ChevronsUpDown className="h-3.5 w-3.5 shrink-0 text-muted-foreground" />
        </button>
      </div>
    </div>
  );

  return (
    <div className="stripe-canvas flex min-h-screen flex-col lg:flex-row">
      {navigating && <div className="fixed inset-x-0 top-0 z-50 h-0.5 overflow-hidden bg-primary/20"><div className="stripe-mesh-bar h-full w-1/2 animate-pulse" /></div>}
      <aside className="hidden lg:sticky lg:top-0 lg:flex lg:h-screen lg:w-60 lg:shrink-0 lg:flex-col border-r border-border bg-card/95 backdrop-blur-md">{sidebar}</aside>
      <header className="sticky top-0 z-30 flex h-14 items-center justify-between border-b border-border bg-card/95 px-4 backdrop-blur-md lg:hidden">
        <div className="flex items-center gap-2.5">
          <Button variant="outline" size="icon-sm" onClick={() => setDrawerOpen(true)} aria-label="打开菜单"><Menu className="h-4 w-4" /></Button>
          <a href={adminPath} onClick={(e) => go(e, adminPath)} className="flex items-center gap-2 text-foreground no-underline">
            <BrandMark className="h-6 w-6 text-primary" /><span className="text-sm font-bold tracking-tight">LitePay</span>
          </a>
        </div>
        <div className="flex items-center gap-2">
          <ThemeToggle className="h-8 w-8" />
          <Button variant="outline" size="xs" onClick={handleLogout} loading={loggingOut}>退出</Button>
        </div>
      </header>
      {drawerOpen && (
        <div className="fixed inset-0 z-40 flex bg-[#0a2540]/45 backdrop-blur-xs lg:hidden" onClick={(e) => { if (e.target === e.currentTarget) setDrawerOpen(false); }}>
          <div className="w-64 max-w-[82vw] bg-card shadow-2xl">{sidebar}</div>
        </div>
      )}
      <main className="min-w-0 flex-1">
        <div className="mx-auto w-full max-w-[1280px] px-4 py-6 sm:px-6 lg:px-8 lg:py-8">
          <div className="mb-1 hidden justify-end lg:flex"><ThemeToggle className="h-8 w-8" /></div>
          {base.proxy_warning && base.proxy_notice && (
            <Notice className="mb-5" icon={<ShieldAlert className="mt-0.5 h-4 w-4 shrink-0 text-[#d97706] dark:text-amber-400" />}>{base.proxy_notice}</Notice>
          )}
          {base.flash && !base.flash_ok && <Notice tone="danger" className="mb-5">{base.flash}</Notice>}
          <div className="animate-fade-up">{children}</div>
        </div>
      </main>
    </div>
  );
}
