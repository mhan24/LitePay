import React, { useEffect, useMemo, useState } from "react";
import { AlertTriangle, ArrowRight, CheckCircle2, Clock, ExternalLink, Lock, RefreshCw, ShieldCheck, XCircle } from "lucide-react";
import { fetchPage, isSafeURL, postForm } from "../lib/api";
import type { BootstrapPayload, BuyerErrorData, CashierData } from "../lib/types";
import { Badge, BrandMark, Button, buttonClass, Card, cn, CopyBox, CopyButton, Notice, Separator, ThemeToggle, toast } from "../components/ui";

const pad = (n: number) => (n < 10 ? "0" + n : String(n));
const splitDecimal = (a: string): [string, string] => { const i = a.indexOf("."); return i < 0 ? [a, ""] : [a.slice(0, i), a.slice(i)]; };
const defaultProvider = (d: CashierData) => !d.needs_provider ? d.provider : ((d.providers || []).filter((p) => p.enabled).find((p) => p.selected)?.key || (d.providers || []).find((p) => p.enabled)?.key || "");

function CheckoutShell({ data, bar, children }: { data: CashierData; bar: React.ReactNode; children: React.ReactNode }) {
  return (
    <div className="min-h-screen bg-card lg:grid lg:grid-cols-12">
      <div className="lg:col-span-5">
        <aside className="stripe-canvas relative flex flex-col justify-between border-b border-border px-5 py-6 sm:px-8 lg:min-h-screen lg:border-r lg:border-b-0 lg:px-12 lg:py-12">
          <div className="mx-auto w-full max-w-md lg:ml-auto lg:mr-0">
            <div className="flex items-center justify-between gap-3">
              <a href="/" className="inline-flex items-center gap-2.5 text-base font-bold tracking-tight text-foreground no-underline"><BrandMark className="h-7 w-7 text-primary" /><span>LitePay</span><Badge variant="default" className="text-[10px] font-semibold tracking-wide uppercase">Checkout</Badge></a>
              <div className="lg:hidden"><ThemeToggle className="h-8 w-8" /></div>
            </div>
            <div className="mt-7 lg:mt-10">
              <div className="text-xs font-medium text-muted-foreground">{data.name || "支付订单"}</div>
              <div className="mt-1.5 flex items-baseline gap-2"><span className="font-mono-num text-4xl font-bold tracking-tight text-foreground">${data.origin_money}</span><span className="text-sm font-semibold text-muted-foreground">USD</span></div>
              <div className="mt-2.5 inline-flex items-center gap-1.5 text-xs text-muted-foreground"><ShieldCheck className="h-3.5 w-3.5 text-[#00b894] dark:text-[#00d4b6]" /><span>交易所站内转账 · 0 网络手续费 · 自动到账核销</span></div>
            </div>
            <Separator className="my-6" />
            <dl className="space-y-4 text-xs">
              {data.name && <div className="flex items-start justify-between gap-4"><dt className="shrink-0 text-muted-foreground">商品明细</dt><dd className="text-right font-medium text-foreground break-words">{data.name}</dd></div>}
              <div className="flex items-center justify-between gap-4"><dt className="shrink-0 text-muted-foreground">折算汇率</dt><dd className="font-mono-num font-medium text-foreground">1 USDT / USDC = 1 USD</dd></div>
              <div className="flex items-center justify-between gap-4"><dt className="shrink-0 text-muted-foreground">创建时间</dt><dd className="font-mono-num text-muted-foreground">{data.created_at}</dd></div>
              {data.expired_at && <div className="flex items-center justify-between gap-4"><dt className="shrink-0 text-muted-foreground">付款截止</dt><dd className="font-mono-num text-muted-foreground">{data.expired_at}</dd></div>}
            </dl>
            <Separator className="my-6" />
            <div className="space-y-2.5">
              <CopyBox label="商户订单号" value={data.out_trade_no} className="bg-card/80 px-3 py-2" />
              <CopyBox label="网关流水号" value={data.trade_no} className="bg-card/80 px-3 py-2" />
            </div>
            {data.note && <div className="mt-5 rounded-lg border border-border/80 bg-card/60 px-3.5 py-2.5 text-xs leading-relaxed text-muted-foreground">{data.note}</div>}
          </div>
          <div className="mx-auto mt-8 hidden w-full max-w-md items-center justify-between text-[11px] text-muted-foreground lg:ml-auto lg:mr-0 lg:flex">
            <span className="inline-flex items-center gap-1.5"><Lock className="h-3 w-3" /><span>Powered by LitePay Gateway</span></span><span>实时链下/站内自动对账</span>
          </div>
        </aside>
      </div>
      <main className="relative flex flex-col bg-card lg:col-span-7 lg:min-h-screen">
        {bar}
        <div className="hidden justify-end px-8 pt-6 lg:flex"><ThemeToggle className="h-8 w-8" /></div>
        {children}
      </main>
    </div>
  );
}

// The server reports time left when preparing the response. Count transport
// and script startup against the quote rather than granting extra payment time.
function initialQuoteTime() {
  const navigation = performance.getEntriesByType("navigation")[0] as PerformanceNavigationTiming | undefined;
  if (!navigation || !Number.isFinite(navigation.requestStart)) return Date.now();
  return Date.now() - Math.max(0, performance.now() - navigation.requestStart);
}

const quoteDeadline = (start: number, seconds: number) => Number.isFinite(seconds) && seconds > 0 ? start + seconds * 1000 : 0;
const secondsLeft = (deadline: number) => Math.max(0, Math.ceil((deadline - Date.now()) / 1000));

export function CashierView({ initial: data, requestedAt, onBootstrap }: {
  initial: CashierData; requestedAt?: number; onBootstrap: (payload: BootstrapPayload, requestedAt?: number) => void;
}) {
  const [deadline, setDeadline] = useState(() => quoteDeadline(requestedAt ?? initialQuoteTime(), data.remain_seconds));
  const [remain, setRemain] = useState(() => secondsLeft(deadline));
  const [selectedProvider, setSelectedProvider] = useState(() => defaultProvider(data));
  const [submitting, setSubmitting] = useState(false);
  const [formError, setFormError] = useState<string | null>(null);
  const [refresh, setRefresh] = useState<"status" | "reselect" | null>(remain === 0 ? "status" : null);
  const [retry, setRetry] = useState(0);
  const [refreshFailed, setRefreshFailed] = useState(false);
  const [statusUnavailable, setStatusUnavailable] = useState(false);

  // Once the old instruction may be obsolete, keep it hidden until a fresh
  // checkout or result arrives. Never repeat the payment selection POST.
  useEffect(() => {
    if (!refresh) return;
    const controller = new AbortController();
    let timer: number;
    setRefreshFailed(false);
    const url = `/pay/${encodeURIComponent(data.trade_no)}${refresh === "reselect" ? "?reselect=1" : ""}`;
    const started = Date.now();
    fetchPage(url, controller.signal).then(res => {
      if (controller.signal.aborted) return;
      const { payload } = res;
      if (payload?.page === "buyer_error") {
        // Generic errors omit the order. A reselection link must point back to this checkout.
        const error: BuyerErrorData = payload.data;
        if (error.trade_no === data.trade_no) return onBootstrap(payload);
        // Business failures stay visible without offering another order's payment.
        // A generic read failure is transient, so keep the stale instruction
        // hidden and retry instead of stranding the buyer on a static error.
        if (!error.trade_no && !error.can_reselect && !error.retryable) return onBootstrap(payload);
        throw new Error("Transient checkout read failure");
      }
      if (res.status !== 200 || (payload?.page !== "cashier" && payload?.page !== "result") ||
        payload.data.trade_no !== data.trade_no) throw new Error("Unexpected checkout response");
      // A cached zero-second quote would immediately remount and refresh again.
      if (payload.page === "cashier" && quoteDeadline(started, payload.data.remain_seconds) <= Date.now()) throw new Error("Expired quote");
      onBootstrap(payload, started);
    }).catch(() => {
      if (controller.signal.aborted) return;
      setRefreshFailed(true);
      timer = window.setTimeout(() => setRetry(n => n + 1), Math.min(30000, 3000 * 2 ** retry));
    });
    return () => { controller.abort(); window.clearTimeout(timer); };
  }, [data.trade_no, onBootstrap, refresh, retry]);

  useEffect(() => {
    if (refresh) return;
    let timer: number;
    const tick = () => {
      window.clearTimeout(timer);
      const next = secondsLeft(deadline);
      setRemain(next);
      if (next === 0) setRefresh("status");
      else timer = window.setTimeout(tick, Math.min(1000, deadline - Date.now()));
    };
    tick();
    document.addEventListener("visibilitychange", tick);
    return () => { window.clearTimeout(timer); document.removeEventListener("visibilitychange", tick); };
  }, [refresh, deadline]);

  const isTransferStage = !data.needs_provider && !data.needs_currency;
  useEffect(() => {
    if (data.needs_currency) return;
    const url = new URL(window.location.href);
    if (!url.searchParams.has("reselect") && !url.searchParams.has("provider")) return;
    if (isTransferStage) url.searchParams.delete("reselect");
    url.searchParams.delete("provider");
    window.history.replaceState(window.history.state, "", url);
  }, [isTransferStage, data.needs_currency]);

  useEffect(() => {
    if (submitting || refresh) return;
    let disposed = false, runs = 0, failures = 0, retryUntil = 0, timer: number | null = null, activeController: AbortController | null = null;
    const schedule = (ms: number) => { if (disposed) return; if (timer !== null) window.clearTimeout(timer); timer = window.setTimeout(poll, ms); };
    const poll = async () => {
      if (disposed || activeController) return;
      const wait = retryUntil - Date.now();
      if (wait > 0) { schedule(wait); return; }
      const controller = new AbortController(); activeController = controller;
      const timeoutId = window.setTimeout(() => controller.abort(), 8000);
      const started = Date.now();
      let retryAfter = 0;
      try {
        const res = await fetch(`/api/order/status?order_id=${encodeURIComponent(data.trade_no)}`, { cache: "no-store", signal: controller.signal });
        if (!res.ok) { retryAfter = Math.min(120000, Math.max(0, Number(res.headers.get("Retry-After")) * 1000 || 0)); throw new Error("status unavailable"); }
        const json = await res.json();
        if (disposed) return;
        if (!json || json.code !== 0 || !json.data) throw new Error("invalid status");
        const d = json.data;
        const updatedDeadline = quoteDeadline(started, d.remain_seconds);
        const accepting = d.accepting_payment === true && d.payment_phase === "accepting_payment";
        const sameStage = isTransferStage
          ? accepting && d.status === "READY" && d.provider === data.provider && d.currency === data.currency && d.amount === data.amount
          : d.status === data.status && (accepting || d.reselection_available === true);
        // The provider in a preview may differ from the saved instruction.
        // Compare the server's selection counter across tabs instead.
        const changed = Number.isInteger(data.selection_changes) && Number.isInteger(d.selection_changes) &&
          d.selection_changes !== data.selection_changes;
        if (d.trade_no !== data.trade_no || changed || !sameStage || updatedDeadline <= Date.now() ||
          (d.cancellation_review_status && d.cancellation_review_status !== "none")) {
          setRefresh("status");
          return;
        }
        failures = 0; retryUntil = 0; runs++;
        setDeadline(previous => Math.min(previous, updatedDeadline));
        setStatusUnavailable(false);
      } catch {
        if (!disposed) {
          setStatusUnavailable(true);
          failures = Math.min(failures + 1, 5);
          if (retryAfter > 0) retryUntil = Math.max(retryUntil, Date.now() + retryAfter);
        }
      } finally { window.clearTimeout(timeoutId); activeController = null; }
      if (!disposed) {
        let delay = !isTransferStage ? 10000 : runs < 30 ? 3000 : runs < 120 ? 5000 : 10000;
        if (failures > 0) delay = Math.min(30000, delay * Math.pow(2, failures - 1));
        if (document.hidden) delay = Math.max(delay, 10000);
        schedule(delay);
      }
    };
    const onVis = () => { if (!document.hidden && !activeController) schedule(150); };
    document.addEventListener("visibilitychange", onVis);
    schedule(isTransferStage ? 1800 : formError ? 500 : 10000);
    return () => { disposed = true; if (timer !== null) window.clearTimeout(timer); activeController?.abort(); document.removeEventListener("visibilitychange", onVis); };
  }, [isTransferStage, data.trade_no, data.status, data.provider, data.currency, data.amount, data.selection_changes, refresh, submitting, formError]);

  const activeProviderObj = useMemo(() => (data.providers || []).find((p) => p.key === selectedProvider), [data.providers, selectedProvider]);

  const providerName = activeProviderObj?.name || data.provider_name;
  const handleSelectPayment = async (providerKey: string, currency: string) => {
    if (submitting || refresh || Date.now() >= deadline) return;
    setSubmitting(true); setFormError(null);
    try {
      const res = await postForm("/api/order/payment", {
        trade_no: data.trade_no, provider: providerKey, currency, selection_changes: data.selection_changes?.toString(),
      });
      if (res.data.ok) { setRefresh("status"); return; }
      const msg = res.data.message || "无法生成付款指令，请稍后重试或切换其他平台";
      toast.error(msg);
      if (res.status === 409 || res.status >= 500) { setRefresh("status"); return; }
      setFormError(msg);
    } catch { setRefresh("status"); } finally { setSubmitting(false); }
  };

  if (refresh || statusUnavailable) return (
    <CheckoutShell data={data} bar={null}>
      <div className="mx-auto my-auto w-full max-w-xl p-8 text-center">
        <h1 className="text-lg font-bold">{refreshFailed ? "暂时无法查询订单" : !refresh ? "暂时无法确认收款状态" : "正在更新订单状态"}</h1>
        <p className="my-3 text-sm text-muted-foreground">请暂停转账，等待最新订单信息。如已付款，请勿重复支付。</p>
        {!refresh && <p className="text-sm text-muted-foreground">页面会自动重试查询。</p>}
        {refreshFailed && <Button onClick={() => setRetry(n => n + 1)}>重新查询</Button>}
      </div>
    </CheckoutShell>
  );

  const progressPct = data.total_seconds > 0 ? Math.max(0, Math.min(100, Math.round((remain / data.total_seconds) * 100))) : 0;
  const isUrgent = remain > 0 && remain <= 120;
  const [intPart, fracPart] = splitDecimal(data.amount || "");

  return (
    <CheckoutShell data={data} bar={<div className="h-1 w-full bg-secondary"><div className={cn("h-full transition-all duration-1000 ease-linear", isUrgent ? "bg-destructive" : "stripe-mesh-bar")} style={{ width: `${progressPct}%` }} /></div>}>
      <div className="mx-auto flex w-full max-w-xl flex-1 flex-col justify-center px-5 py-7 sm:px-8 lg:py-8">
        <div className="animate-fade-up">
          <div className="flex flex-wrap items-center justify-between gap-3">
            <div className="flex items-center gap-2 text-xs font-medium">
              <span className={cn("inline-flex h-5 w-5 items-center justify-center rounded-full text-[11px] font-bold", !isTransferStage ? "bg-primary text-primary-foreground" : "bg-[#e6faf5] text-[#0b7a5a] dark:bg-[#00d4b6]/15 dark:text-[#4ef0d4]")}>1</span>
              <span className={!isTransferStage ? "font-semibold text-foreground" : "text-muted-foreground"}>选择渠道</span><span className="text-border">/</span>
              <span className={cn("inline-flex h-5 w-5 items-center justify-center rounded-full text-[11px] font-bold", isTransferStage ? "bg-primary text-primary-foreground" : "bg-secondary text-muted-foreground")}>2</span>
              <span className={isTransferStage ? "font-semibold text-foreground" : "text-muted-foreground"}>站内转账</span>
            </div>
            <Badge variant={isUrgent ? "destructive" : "secondary"} className="font-mono-num px-3 py-1 text-xs"><Clock className="h-3.5 w-3.5" /><span>剩余 {pad(Math.floor(remain / 60))}:{pad(remain % 60)}</span></Badge>
          </div>
          {formError && <Notice tone="danger" className="mt-5">{formError}</Notice>}

          {!isTransferStage ? (
            <div className="mt-6 space-y-6">
              <div className="flex flex-wrap items-center justify-between gap-3">
                <div>
                  <h1 className="text-xl font-bold tracking-tight text-foreground">{data.needs_currency ? "选择付款币种" : "选择收款交易所与币种"}</h1>
                  {data.needs_provider && <p className="mt-1 text-xs text-muted-foreground">请选择您持有付款币种的交易所，选定币种后即可查看准确的转账金额。</p>}
                </div>
                {data.needs_currency && data.can_reselect && (
                  <Button variant="ghost" size="sm" disabled={submitting} onClick={() => setRefresh("reselect")}><RefreshCw className="h-3.5 w-3.5" /><span>更换方式</span></Button>
                )}
              </div>
              {data.needs_provider && (data.providers || []).length > 0 && (
                <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
                  {(data.providers || []).map((p) => {
                    const active = selectedProvider === p.key;
                    return (
                      <div key={p.key} className="flex flex-col">
                        <button type="button" disabled={!p.enabled || submitting} onClick={() => setSelectedProvider(p.key)}
                          className={cn("group relative flex items-center gap-3 rounded-xl border p-3.5 text-left transition-all cursor-pointer", !p.enabled && "cursor-not-allowed opacity-45", active && p.enabled ? "border-primary bg-accent/60 ring-2 ring-primary/20 dark:bg-primary/12" : "border-border bg-card hover:border-slate-300 hover:bg-muted/40 dark:hover:border-white/20")}>
                          <div className="flex h-10 w-10 shrink-0 items-center justify-center rounded-lg border border-border/80 bg-muted/60 p-1.5"><img src={p.logo} alt={p.name} className={cn("h-6 w-6 object-contain", p.key === "okx" && "brand-invert-dark")} /></div>
                          <div className="min-w-0 flex-1">
                            <div className="flex items-center gap-1.5"><span className="text-sm font-semibold text-foreground">{p.name}</span>{active && p.enabled && <span className="h-2 w-2 rounded-full bg-primary" />}</div>
                            <div className="mt-0.5 text-[11px] text-muted-foreground">{p.enabled ? p.currencies.map((c) => c.currency).join(" · ") : "暂不可用"}</div>
                            {p.enabled && p.has_success_rate && p.success_label && <div className="mt-0.5 text-[11px] font-medium text-[#0b7a5a] dark:text-[#4ef0d4]">{p.success_label}</div>}
                          </div>
                        </button>
                        {p.enabled && p.register_url && isSafeURL(p.register_url) && <a href={p.register_url} target="_blank" rel="noopener noreferrer" className="mt-1.5 inline-flex items-center gap-1 self-start px-1 text-[11px] font-medium text-primary hover:underline"><span>没有 {p.name} 账号？前往注册</span><ExternalLink className="h-3 w-3" /></a>}
                      </div>
                    );
                  })}
                </div>
              )}
              <Card className="p-4">
                <div className="flex items-center justify-between text-xs"><span className="font-semibold text-foreground">{providerName ? `选择 ${providerName} 付款币种` : "选择付款币种"}</span><span className="font-mono-num text-[11px] text-muted-foreground">1:1 锚定 USD</span></div>
                <div className="mt-3 grid grid-cols-1 gap-2.5 sm:grid-cols-2">
                  {(activeProviderObj?.currencies || data.currency_options || []).map((cur) => (
                    <Button key={cur.currency} size="lg" loading={submitting} disabled={!cur.enabled || submitting} onClick={() => handleSelectPayment(activeProviderObj?.key || data.provider, cur.currency)} className="justify-between px-4">
                      <span className="flex items-center gap-2"><img src={cur.icon} alt={cur.currency} className="h-5 w-5" /><span className="font-bold">{cur.currency}</span></span>
                      <span className="inline-flex items-center gap-1 text-xs opacity-90">去付款<ArrowRight className="h-3.5 w-3.5" /></span>
                    </Button>
                  ))}
                </div>
              </Card>
            </div>
          ) : (
            <div className="mt-6 space-y-5">
              <div className="flex flex-wrap items-center justify-between gap-3">
                <div>
                  <h1 className="text-xl font-bold tracking-tight text-foreground">核对并完成站内转账</h1>
                  <div className="mt-1.5 flex items-center gap-2">
                    <span className="inline-flex items-center gap-1.5 rounded-full border border-border bg-muted/60 px-2.5 py-0.5 text-xs font-semibold text-foreground">{data.provider_logo && <img src={data.provider_logo} alt={data.provider_name} className={cn("h-3.5 w-3.5 object-contain", data.provider === "okx" && "brand-invert-dark")} />}{data.provider_name}</span>
                    <Badge variant="default">{data.currency}</Badge>
                  </div>
                </div>
                {data.can_reselect && <Button variant="ghost" size="sm" onClick={() => setRefresh("reselect")}><RefreshCw className="h-3.5 w-3.5" /><span>更换方式</span></Button>}
              </div>
              <div className="rounded-2xl border border-primary/25 bg-accent/50 p-5 dark:border-primary/35 dark:bg-primary/10">
                <div className="flex flex-col gap-4 sm:flex-row sm:items-center sm:justify-between">
                  <div>
                    <div className="text-xs font-semibold text-primary">应付精确金额（务必包含小数）</div>
                    <div className="mt-1.5 flex items-baseline gap-1.5"><span className="font-mono-num text-4xl font-extrabold tracking-tight text-foreground">{intPart}{fracPart && <span className="text-primary">{fracPart}</span>}</span><span className="text-sm font-bold text-muted-foreground">{data.currency}</span></div>
                  </div>
                  <CopyButton value={data.amount} label="复制应付金额" variant="default" size="lg" />
                </div>
              </div>
              {data.has_payee && (
                <Card className="p-4">
                  <div className="flex flex-col gap-3 sm:flex-row sm:items-center sm:justify-between">
                    <div><div className="text-xs font-medium text-muted-foreground">{data.provider_name} 收款 UID</div><div className="mt-1 font-mono-num text-2xl font-bold tracking-wider text-foreground select-all">{data.uid}</div></div>
                    <CopyButton value={data.uid} label="复制收款 UID" variant="outline" size="default" />
                  </div>
                </Card>
              )}
              <Notice>请在 <strong>{data.provider_name}</strong> App 中选择「<strong>站内转账 / 内部转账</strong>」，向上述 UID 转入完整金额 <strong className="font-mono-num">{data.amount} {data.currency}</strong>。多转或少转均无法自动核销。</Notice>
              <div className="flex items-center gap-3 rounded-xl border border-border bg-muted/50 px-4 py-3 text-xs text-muted-foreground">
                <span className="relative flex h-2.5 w-2.5 shrink-0"><span className="absolute inline-flex h-full w-full animate-ping rounded-full bg-[#00b894] opacity-75" /><span className="relative inline-flex h-2.5 w-2.5 rounded-full bg-[#00b894]" /></span>
                <span>正在实时监听交易所站内到账流水，确认后页面将自动刷新；如已转账，请勿重复支付。</span>
              </div>
            </div>
          )}
        </div>
      </div>
    </CheckoutShell>
  );
}

const TONE_WRAP = {
  success: ["bg-[#e6faf5] text-[#0b7a5a] dark:bg-[#00d4b6]/15 dark:text-[#4ef0d4]", "bg-[#00b894]"],
  warning: ["bg-[#fff7e6] text-[#9a5b00] dark:bg-amber-500/15 dark:text-amber-300", "stripe-mesh-bar"],
  info: ["bg-[#ebf5ff] text-[#005bb5] dark:bg-sky-500/15 dark:text-sky-300", "stripe-mesh-bar"],
  destructive: ["bg-[#fff0f3] text-[#c01034] dark:bg-rose-500/15 dark:text-rose-300", "bg-destructive"],
  secondary: ["bg-secondary text-muted-foreground", "stripe-mesh-bar"],
} as const;

function resolveResultMeta(d: CashierData) {
  if (d.cancellation_review) {
    if (d.refund_recheck) return { heading: "退款凭证需重新核对", subtitle: "网关正在复核此订单的历史退款记录，请联系商户确认最新退款进度。", tone: "warning" as const, Icon: AlertTriangle };
    if (d.refund_recorded) return { heading: "退款凭证已登记", subtitle: "商户已登记原路退款凭证，请查收原付款交易所账户的实际到账情况。", tone: "success" as const, Icon: CheckCircle2 };
    return { heading: "转账待商户核对", subtitle: "订单关闭后检测到您的到账记录，已自动转交商户人工核对退款。", tone: "warning" as const, Icon: AlertTriangle };
  }
  if (d.settlement_pending) return { heading: "正在核对到账", subtitle: "付款窗口已结束，请勿继续转账。您可以稍后重新打开此页查看结果。", tone: "info" as const, Icon: Clock };
  if (d.status === "PAID") {
    if (d.merchant_review || d.notify_status === "EXHAUSTED") return { heading: "款项已到账 · 待商户确认", subtitle: "请联系商户核对订单和交付进度，请勿重复付款。", tone: "warning" as const, Icon: AlertTriangle };
    if (d.notify_status !== "SUCCESS") return { heading: "款项已到账", subtitle: "商城尚未确认收到付款通知，请勿重复付款。", tone: "info" as const, Icon: Clock };
    return { heading: "款项已到账", subtitle: "商城已收到付款通知，商品交付进度请以商城订单为准。", tone: "success" as const, Icon: CheckCircle2 };
  }
  if (d.status === "CANCELED") return { heading: "订单已取消", subtitle: "此订单已被关闭，请勿再向收款账号转账。", tone: "destructive" as const, Icon: XCircle };
  return { heading: "订单已过期", subtitle: "已超过付款有效期，如需购买请返回商城重新下单。", tone: "secondary" as const, Icon: Clock };
}

export function ResultView({ initial: data, onBootstrap }: { initial: CashierData; onBootstrap: (payload: BootstrapPayload) => void }) {
  const [redirectCountdown, setRedirectCountdown] = useState<number | null>(null);
  const paid = data.status === "PAID" && !data.cancellation_review && !data.settlement_pending;
  const awaitingAck = paid && !data.merchant_review && data.notify_status === "PENDING";
  const redirect = paid && !data.merchant_review && data.notify_status === "SUCCESS" && isSafeURL(data.return_url);

  useEffect(() => {
    if (!data.settlement_pending && !awaitingAck) return;
    const controller = new AbortController();
    let timer: number;
    const poll = async () => {
      try {
        const res = await fetchPage(`/pay/${encodeURIComponent(data.trade_no)}`, controller.signal);
        if (!controller.signal.aborted && res.status === 200 && res.payload?.page === "result" && res.payload.data.trade_no === data.trade_no) {
          onBootstrap(res.payload);
        }
      } catch { /* Keep the last known result while offline. */ }
      if (!controller.signal.aborted) timer = window.setTimeout(poll, document.hidden ? 30000 : 4000);
    };
    timer = window.setTimeout(poll, 4000);
    return () => { controller.abort(); window.clearTimeout(timer); };
  }, [data.settlement_pending, awaitingAck, data.trade_no, onBootstrap]);

  useEffect(() => {
    if (!redirect) return;
    let seconds = 3;
    setRedirectCountdown(3);
    const id = window.setInterval(() => {
      setRedirectCountdown(--seconds);
      if (seconds === 0) { window.clearInterval(id); window.location.href = data.return_url; }
    }, 1000);
    return () => window.clearInterval(id);
  }, [redirect, data.return_url]);

  const { heading, subtitle, tone, Icon } = resolveResultMeta(data);
  const [iconWrap, barCls] = TONE_WRAP[tone];

  return (
    <CheckoutShell data={data} bar={<div className={cn("h-1 w-full", barCls)} />}>
      <div className="mx-auto flex w-full max-w-lg flex-1 flex-col justify-center px-5 py-10 sm:px-8">
        <Card className="animate-fade-up p-7 sm:p-8">
          <div className={cn("inline-flex h-12 w-12 items-center justify-center rounded-2xl", iconWrap)}><Icon className="h-6 w-6" /></div>
          <h1 className="mt-5 text-2xl font-bold tracking-tight text-foreground">{heading}</h1>
          <p className="mt-2 text-sm leading-relaxed text-muted-foreground">{subtitle}</p>
          {((paid && data.amount) || (data.review_amounts && data.review_amounts.length > 0)) && (
            <div className="mt-6 rounded-xl border border-border bg-muted/50 p-4">
              <div className="text-xs text-muted-foreground">{data.cancellation_review ? "核对到账金额" : "到账金额"}</div>
              {data.review_amounts && data.review_amounts.length > 0
                ? <div className="mt-1 flex flex-wrap gap-2">{data.review_amounts.map((amt, i) => <span key={i} className="font-mono-num text-xl font-bold text-foreground">{amt}</span>)}</div>
                : <div className="mt-1 flex items-baseline gap-1.5"><span className="font-mono-num text-2xl font-bold text-foreground">{data.amount}</span><span className="text-xs font-semibold text-muted-foreground">{data.currency}</span></div>}
            </div>
          )}
          {isSafeURL(data.return_url) && (
            <div className="mt-6 flex flex-wrap items-center gap-3">
              <a href={data.return_url} className={buttonClass("default", "lg")}><span>返回商城</span><ArrowRight className="h-4 w-4" /></a>
              {redirect && redirectCountdown !== null && redirectCountdown > 0 && <span className="text-xs text-muted-foreground">{redirectCountdown} 秒后自动跳转…</span>}
            </div>
          )}
        </Card>
      </div>
    </CheckoutShell>
  );
}

export function BuyerErrorView({ data }: { data: BuyerErrorData }) {
  return (
    <div className="stripe-canvas flex min-h-screen flex-col">
      <header className="mx-auto flex w-full max-w-4xl items-center justify-between px-5 py-5">
        <a href="/" className="inline-flex items-center gap-2.5 text-base font-bold tracking-tight text-foreground no-underline"><BrandMark className="h-7 w-7 text-primary" /><span>LitePay</span></a>
        <ThemeToggle className="h-8 w-8" />
      </header>
      <main className="mx-auto flex w-full max-w-md flex-1 items-center px-5 pb-16">
        <Card className="animate-fade-up w-full overflow-hidden">
          <div className="h-1 w-full bg-destructive" />
          <div className="p-7">
            <div className="inline-flex h-11 w-11 items-center justify-center rounded-xl bg-[#fff0f3] text-[#c01034] dark:bg-rose-500/15 dark:text-rose-300"><AlertTriangle className="h-5 w-5" /></div>
            <h1 className="mt-4 text-lg font-bold text-foreground">{data.title || "暂时无法收款"}</h1>
            <p className="mt-2 text-sm leading-relaxed text-muted-foreground">{data.detail}</p>
            {data.can_reselect && data.trade_no && <div className="mt-5"><a href={`/pay/${encodeURIComponent(data.trade_no)}?reselect=1`} className={buttonClass("default", "default")}><RefreshCw className="h-3.5 w-3.5" /><span>选择其他付款方式</span></a></div>}
            {data.retryable && !data.can_reselect && <div className="mt-5"><Button onClick={() => window.location.reload()}><RefreshCw className="h-3.5 w-3.5" /><span>重新查询</span></Button></div>}
          </div>
        </Card>
      </main>
    </div>
  );
}
