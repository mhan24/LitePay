import React, { useEffect, useState } from "react";
import { History, LayoutDashboard, Store, LogOut, Menu, Moon, Receipt, Sliders, Sun, X, ChevronDown, UserCog } from "kubai-icons-react/line";
import { navClick, postForm } from "../lib/api";
import { useT } from "../lib/i18n";
import { useTheme } from "../lib/theme";
import type { AdminBase } from "../lib/types";
import { Wordmark, Button, DisplayControls, Notice, toast } from "./ui";

export function AdminShell({
  base,
  adminPath,
  navigating = false,
  onNavigate,
  children,
}: {
  base: AdminBase;
  adminPath: string;
  navigating?: boolean;
  onNavigate: (url: string) => void;
  children: React.ReactNode;
}) {
  const [menuOpen, setMenuOpen] = useState(false);
  const [loggingOut, setLoggingOut] = useState(false);
  const { theme, toggle } = useTheme();
  const t = useT();

  useEffect(() => {
    if (!base.flash) return;
    (!base.flash_ok ? toast.error : base.flash_warn ? toast.warning : toast.success)(base.flash);
  }, [base.flash, base.flash_ok, base.flash_warn]);

  useEffect(() => {
    if (!menuOpen) return;
    const onDoc = (e: MouseEvent) => {
      if (!(e.target instanceof Element && e.target.closest("[data-account-menu]"))) setMenuOpen(false);
    };
    const onKey = (e: KeyboardEvent) => {
      if (e.key === "Escape") setMenuOpen(false);
    };
    document.addEventListener("mousedown", onDoc);
    window.addEventListener("keydown", onKey);
    return () => {
      document.removeEventListener("mousedown", onDoc);
      window.removeEventListener("keydown", onKey);
    };
  }, [menuOpen]);

  const navItems = [
    ["dashboard", t("navDashboard"), adminPath, LayoutDashboard],
    ["orders", t("navOrders"), `${adminPath}/orders`, Receipt],
    ["settings", t("navSettings"), `${adminPath}/settings`, Sliders],
    ["integration", t("navIntegration"), `${adminPath}/integration`, Store],
    ["audit", t("navAudit"), `${adminPath}/audit`, History],
  ] as const;

  const go = (e: React.MouseEvent<HTMLAnchorElement>, href: string) =>
    navClick(e, href, (u) => {
      setMenuOpen(false);
      onNavigate(u);
    });

  const handleLogout = async () => {
    if (loggingOut) return;
    setLoggingOut(true);
    try {
      const res = await postForm(`${adminPath}/logout`, { csrf: base.csrf });
      if (!res.data.ok && res.status !== 401) {
        toast.error(res.data.message || "退出登录失败");
        setLoggingOut(false);
        return;
      }
      window.location.replace(res.data.redirect || `${adminPath}/login`);
    } catch {
      toast.error("退出登录失败，请刷新重试");
      setLoggingOut(false);
    }
  };

  return (
    <div className="console">
      <header className="mast">
        <div className="frame">
          <a href={adminPath} onClick={(e) => go(e, adminPath)}>
            <Wordmark />
          </a>
          <nav aria-label="控制台导航">
            {navItems.map(([key, label, href, Icon]) => (
              <a key={key} href={href} aria-current={base.active === key ? "page" : undefined} onClick={(e) => go(e, href)}>
                <Icon trigger="auto" size={17} strokeWidth={1.85} />
                {label}
              </a>
            ))}
          </nav>
          <DisplayControls />
          <aside data-account-menu="" className="account">
            <button
              className="profile"
              type="button"
              aria-expanded={menuOpen}
              aria-label={(base.user || "admin") + " · 会话已保护"}
              onClick={() => setMenuOpen(!menuOpen)}
            >
              <strong>{(base.user || "A").slice(0, 1).toUpperCase()}</strong>
              <span>{base.user || "admin"}</span>
              <ChevronDown size={14} strokeWidth={1.85} trigger="none" />
            </button>
            <Button
              className="account-toggle"
              variant="ghost"
              size="icon-sm"
              aria-expanded={menuOpen}
              aria-label={menuOpen ? "关闭菜单" : "打开菜单"}
              onClick={() => setMenuOpen(!menuOpen)}
            >
              {menuOpen ? <X size={17} strokeWidth={1.85} /> : <Menu size={17} strokeWidth={1.85} />}
            </Button>
            {menuOpen && (
              <div className="flyout">
                <p>
                  {t("accountTitle")} · {base.user || "admin"}
                </p>
                <button
                  onClick={() => {
                    setMenuOpen(false);
                    onNavigate(adminPath + "/settings?view=account");
                  }}
                >
                  <UserCog size={16} strokeWidth={1.85} trigger="auto" />
                  {t("accountSecurity")}
                </button>
                <button
                  onClick={() => {
                    setMenuOpen(false);
                    toggle();
                  }}
                >
                  {theme === "dark" ? <Sun size={16} strokeWidth={1.85} /> : <Moon size={16} strokeWidth={1.85} />}
                  {theme === "dark" ? t("switchToLight") : t("switchToDark")}
                </button>
                <button disabled={loggingOut} onClick={handleLogout}>
                  <LogOut size={16} strokeWidth={1.85} trigger="auto" />
                  {t("signOut")}
                </button>
              </div>
            )}
          </aside>
        </div>
        {navigating && <progress aria-label="页面加载中" />}
      </header>
      <main className="frame">
        {base.proxy_warning && base.proxy_notice && <Notice>{base.proxy_notice}</Notice>}
        {base.flash && !base.flash_ok && <Notice tone="danger">{base.flash}</Notice>}
        {children}
      </main>
    </div>
  );
}
