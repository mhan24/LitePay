import React, { useCallback, useEffect, useRef, useState } from "react";
import { createRoot } from "react-dom/client";
import { CircleAlert, LayoutDashboard, ArrowLeft } from "kubai-icons-react/line";
import { fetchPage } from "./lib/api";
import { LanguageContext, useLangState } from "./lib/i18n";
import { ThemeContext, useThemeState } from "./lib/theme";
import type {
  AdminErrorData,
  AdminLoginData,
  AuditData,
  BootstrapPayload,
  BuyerErrorData,
  CashierData,
  DashboardData,
  IntegrationData,
  OrderDetailData,
  OrdersData,
} from "./lib/types";
import { Button, toast, Toaster } from "./components/ui";
import { AdminShell } from "./components/AdminShell";
import { BuyerErrorView, CashierView, ResultView } from "./pages/CashierApp";
import { AdminLogin } from "./pages/AdminLogin";
import { AdminDashboard } from "./pages/AdminDashboard";
import { AdminOrders } from "./pages/AdminOrders";
import { AdminOrderDetail } from "./pages/AdminOrderDetail";
import { AdminSettings } from "./pages/AdminSettings";
import { AdminIntegration } from "./pages/AdminIntegration";
import { AdminAudit } from "./pages/AdminAudit";

function readInitialBootstrap(): BootstrapPayload {
  const el = document.getElementById("litepay-bootstrap");
  if (!el?.textContent) {
    return {
      page: "buyer_error",
      title: "LitePay",
      admin_path: "/admin",
      data: { title: "页面初始化失败", detail: "未读取到引导数据，请刷新页面重试。", can_reselect: false },
    };
  }
  return JSON.parse(el.textContent) as BootstrapPayload;
}

function AdminError({ data, adminPath, onNavigate }: { data: AdminErrorData; adminPath: string; onNavigate: (url: string) => void }) {
  return (
    <section className="outcome admin-error" data-tone="destructive">
      <span className="outcome-icon" aria-hidden="true">
        <CircleAlert strokeWidth={1.85} trigger="none" />
      </span>
      <h1>{data.base.title || "未能读取页面数据"}</h1>
      <p>{data.error}</p>
      <div className="flex flex-wrap items-center justify-center gap-3">
        <Button variant="outline" size="sm" onClick={() => onNavigate(`${adminPath}/orders`)}>
          <ArrowLeft className="h-3.5 w-3.5" />
          <span>返回订单列表</span>
        </Button>
        <Button size="sm" onClick={() => onNavigate(adminPath)}>
          <LayoutDashboard className="h-3.5 w-3.5" />
          <span>回到收款概览</span>
        </Button>
      </div>
    </section>
  );
}

function AppRouter({ initial }: { initial: BootstrapPayload }) {
  const currentPageKey = () => window.location.pathname + window.location.search;
  const [{ payload, revision, requestedAt, pageKey }, setRoute] = useState<{
    payload: BootstrapPayload;
    revision: number;
    requestedAt?: number;
    pageKey: string;
  }>({ payload: initial, revision: 0, pageKey: currentPageKey() });
  const latestRevision = useRef(0);
  const setPayload = useCallback((next: BootstrapPayload, requestedAt?: number) => {
    setRoute({ payload: next, revision: ++latestRevision.current, requestedAt, pageKey: currentPageKey() });
  }, []);
  const request = useRef<AbortController | null>(null);
  const refreshWaiters = useRef<{ pageKey: string; resolve: () => void }[]>([]);
  const [navigating, setNavigating] = useState(false);

  useEffect(() => {
    if (payload.title) document.title = payload.title;
  }, [payload.title]);

  const loadRoute = useCallback(
    async (url: string, mode: "push" | "pop" | "refresh"): Promise<void> => {
      request.current?.abort();
      const controller = new AbortController();
      request.current = controller;
      // Only a read started after a write can satisfy that write's refresh.
      // Keep the waiters in place if navigation interrupts the request.
      const covered = mode === "refresh" ? refreshWaiters.current.length : 0;
      setNavigating(true);
      try {
        const started = Date.now();
        const res = await fetchPage(url, controller.signal);
        if (controller.signal.aborted) return;
        if (res.status === 401) {
          window.location.href = res.redirect || `${payload.admin_path || "/admin"}/login`;
          return;
        }
        if (res.payload) {
          if (mode === "refresh" && res.status >= 500) {
            toast.error("页面加载失败，请检查网络或刷新重试");
            return;
          }
          if (mode === "push") {
            window.history.pushState(null, "", url);
            window.scrollTo({ top: 0, behavior: "instant" as ScrollBehavior });
          }
          setPayload(res.payload, started);
          return;
        }
        if (mode === "refresh" && res.status >= 500) {
          toast.error("页面加载失败，请检查网络或刷新重试");
          return;
        }
        window.location.href = url;
      } catch {
        if (controller.signal.aborted) return;
        if (mode === "pop") {
          window.location.reload();
          return;
        }
        toast.error("页面加载失败，请检查网络或刷新重试");
      } finally {
        if (request.current === controller) {
          request.current = null;
          setNavigating(false);
          const current = currentPageKey();
          const waiters = refreshWaiters.current;
          for (const [index, item] of waiters.splice(0).entries()) {
            if (index < covered || item.pageKey !== current) item.resolve();
            else waiters.push(item);
          }
          // A failed push leaves the old page visible. Resume its interrupted
          // read, but never refresh a new destination on the old page's behalf.
          if (waiters.length) void loadRoute(current, "refresh");
        }
      }
    },
    [payload.admin_path, setPayload]
  );

  const navigate = useCallback((url: string) => void loadRoute(url, "push"), [loadRoute]);
  const refresh = useCallback(async () => {
    // An action can finish after the user has started editing a different page.
    if (currentPageKey() !== pageKey) return;
    return new Promise<void>((resolve) => {
      refreshWaiters.current.push({ pageKey, resolve });
      if (!request.current) void loadRoute(pageKey, "refresh");
    });
  }, [loadRoute, pageKey]);

  useEffect(() => {
    const onPop = () => void loadRoute(window.location.pathname + window.location.search, "pop");
    window.addEventListener("popstate", onPop);
    return () => window.removeEventListener("popstate", onPop);
  }, [loadRoute]);

  const adminPath = payload.admin_path || "/admin";
  if (payload.page === "cashier")
    return <CashierView key={revision} initial={payload.data as CashierData} requestedAt={requestedAt} onBootstrap={setPayload} />;
  if (payload.page === "result") return <ResultView initial={payload.data as CashierData} onBootstrap={setPayload} />;
  if (payload.page === "buyer_error") return <BuyerErrorView data={payload.data as BuyerErrorData} />;
  if (payload.page === "admin_login") return <AdminLogin data={payload.data as AdminLoginData} adminPath={adminPath} onNavigate={navigate} />;

  const base = payload.data?.base;
  if (!base) return <BuyerErrorView data={{ title: "页面渲染异常", detail: "缺少控制台上下文，请刷新页面。", can_reselect: false }} />;

  const views: Record<string, React.ReactNode> = {
    admin_dashboard: <AdminDashboard data={payload.data as DashboardData} adminPath={adminPath} onNavigate={navigate} onRefresh={refresh} />,
    admin_orders: <AdminOrders key={pageKey} data={payload.data as OrdersData} adminPath={adminPath} onNavigate={navigate} onRefresh={refresh} />,
    admin_order: (
      <AdminOrderDetail
        key={`${pageKey}#${payload.data.review_generation}`}
        data={payload.data as OrderDetailData}
        adminPath={adminPath}
        onNavigate={navigate}
        onRefresh={refresh}
      />
    ),
    admin_settings: <AdminSettings key={revision} data={payload.data} adminPath={adminPath} onNavigate={navigate} />,
    admin_integration: <AdminIntegration key={revision} data={payload.data as IntegrationData} adminPath={adminPath} onRefresh={refresh} />,
    admin_audit: <AdminAudit key={revision} data={payload.data as AuditData} adminPath={adminPath} onNavigate={navigate} onRefresh={refresh} />,
  };

  return (
    <AdminShell base={base} adminPath={adminPath} navigating={navigating} onNavigate={navigate}>
      {views[payload.page] || <AdminError data={payload.data as AdminErrorData} adminPath={adminPath} onNavigate={navigate} />}
    </AdminShell>
  );
}

function App({ initial }: { initial: BootstrapPayload }) {
  const theme = useThemeState();
  const lang = useLangState();
  return (
    <ThemeContext.Provider value={theme}>
      <LanguageContext.Provider value={lang}>
        <AppRouter initial={initial} />
        <Toaster />
      </LanguageContext.Provider>
    </ThemeContext.Provider>
  );
}

const rootEl = document.getElementById("root");
if (rootEl) {
  createRoot(rootEl).render(
    <React.StrictMode>
      <App initial={readInitialBootstrap()} />
    </React.StrictMode>
  );
}
