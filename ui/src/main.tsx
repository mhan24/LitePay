import React, { useCallback, useEffect, useState } from "react";
import { createRoot } from "react-dom/client";
import { fetchPage } from "./lib/api";
import type {
  AdminErrorData,
  AdminLoginData,
  BootstrapPayload,
  BuyerErrorData,
  CashierData,
  DashboardData,
  IntegrationData,
  OrderDetailData,
  OrdersData,
} from "./lib/types";
import { ToastProvider, useToast } from "./components/ui";
import { AdminShell } from "./components/AdminShell";
import { BuyerErrorView, CashierView, ResultView } from "./pages/CashierApp";
import { AdminLogin } from "./pages/AdminLogin";
import { AdminDashboard } from "./pages/AdminDashboard";
import { AdminOrders } from "./pages/AdminOrders";
import { AdminOrderDetail } from "./pages/AdminOrderDetail";
import { AdminSettings } from "./pages/AdminSettings";
import { AdminIntegration } from "./pages/AdminIntegration";
import { AdminError } from "./pages/AdminError";

function readInitialBootstrap(): BootstrapPayload {
  const el = document.getElementById("litepay-bootstrap");
  if (!el || !el.textContent) {
    return {
      page: "buyer_error",
      title: "LitePay",
      admin_path: "/admin",
      data: {
        title: "页面初始化失败",
        detail: "未读取到引导数据，请刷新页面重试。",
        can_reselect: false,
      },
    };
  }
  return JSON.parse(el.textContent) as BootstrapPayload;
}

function AppRouter({ initial }: { initial: BootstrapPayload }) {
  const [payload, setPayload] = useState<BootstrapPayload>(initial);
  const [navigating, setNavigating] = useState(false);
  const toast = useToast();

  useEffect(() => {
    if (payload.title) {
      document.title = payload.title;
    }
  }, [payload.title]);

  const loadRoute = useCallback(
    async (url: string, pushHistory: boolean) => {
      setNavigating(true);
      try {
        const res = await fetchPage(url);
        if (res.status === 401) {
          window.location.href = res.redirect || `${payload.admin_path || "/admin"}/login`;
          return;
        }
        if (res.payload) {
          if (pushHistory) {
            window.history.pushState(null, "", url);
            window.scrollTo({ top: 0, behavior: "instant" as ScrollBehavior });
          }
          setPayload(res.payload);
          return;
        }
        // Fallback full navigation if response was non-JSON (e.g., server redirect)
        window.location.href = url;
      } catch {
        toast.push("error", "页面加载失败，请检查网络或刷新重试");
      } finally {
        setNavigating(false);
      }
    },
    [payload.admin_path, toast]
  );

  const navigate = useCallback(
    (url: string) => {
      void loadRoute(url, true);
    },
    [loadRoute]
  );

  const refresh = useCallback(() => {
    void loadRoute(window.location.pathname + window.location.search, false);
  }, [loadRoute]);

  useEffect(() => {
    const onPopState = () => {
      void loadRoute(window.location.pathname + window.location.search, false);
    };
    window.addEventListener("popstate", onPopState);
    return () => window.removeEventListener("popstate", onPopState);
  }, [loadRoute]);

  const adminPath = payload.admin_path || "/admin";

  // Buyer-facing pages
  if (payload.page === "cashier") {
    return (
      <CashierView
        initial={payload.data as CashierData}
        onBootstrap={(next) => setPayload(next)}
      />
    );
  }
  if (payload.page === "result") {
    return (
      <ResultView
        initial={payload.data as CashierData}
        onBootstrap={(next) => setPayload(next)}
      />
    );
  }
  if (payload.page === "buyer_error") {
    return <BuyerErrorView data={payload.data as BuyerErrorData} />;
  }

  // Admin Login
  if (payload.page === "admin_login") {
    return (
      <AdminLogin
        data={payload.data as AdminLoginData}
        adminPath={adminPath}
        onNavigate={navigate}
      />
    );
  }

  // Authenticated Admin Console Pages
  const base = payload.data?.base;
  if (!base) {
    return (
      <BuyerErrorView
        data={{
          title: "页面渲染异常",
          detail: "缺少控制台上下文，请刷新页面。",
          can_reselect: false,
        }}
      />
    );
  }

  let content: React.ReactNode = null;
  switch (payload.page) {
    case "admin_dashboard":
      content = (
        <AdminDashboard
          data={payload.data as DashboardData}
          adminPath={adminPath}
          onNavigate={navigate}
          onRefresh={refresh}
        />
      );
      break;
    case "admin_orders":
      content = (
        <AdminOrders
          data={payload.data as OrdersData}
          adminPath={adminPath}
          onNavigate={navigate}
          onRefresh={refresh}
        />
      );
      break;
    case "admin_order":
      content = (
        <AdminOrderDetail
          data={payload.data as OrderDetailData}
          adminPath={adminPath}
          onNavigate={navigate}
          onRefresh={refresh}
        />
      );
      break;
    case "admin_settings":
      content = (
        <AdminSettings
          data={payload.data}
          adminPath={adminPath}
          onNavigate={navigate}
          onRefresh={refresh}
        />
      );
      break;
    case "admin_integration":
      content = (
        <AdminIntegration
          data={payload.data as IntegrationData}
          adminPath={adminPath}
          onPayloadUpdate={(nextData) =>
            setPayload((prev) => ({ ...prev, data: nextData }))
          }
          onRefresh={refresh}
        />
      );
      break;
    case "admin_error":
    default:
      content = (
        <AdminError
          data={payload.data as AdminErrorData}
          adminPath={adminPath}
          onNavigate={navigate}
        />
      );
      break;
  }

  return (
    <AdminShell
      base={base}
      adminPath={adminPath}
      navigating={navigating}
      onNavigate={navigate}
    >
      {content}
    </AdminShell>
  );
}

const rootEl = document.getElementById("root");
if (rootEl) {
  const initial = readInitialBootstrap();
  createRoot(rootEl).render(
    <React.StrictMode>
      <ToastProvider>
        <AppRouter initial={initial} />
      </ToastProvider>
    </React.StrictMode>
  );
}
