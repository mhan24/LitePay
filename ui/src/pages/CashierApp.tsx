import React, { useCallback, useEffect, useMemo, useRef, useState } from "react";
import {
  AlertCircle,
  AlertTriangle,
  ArrowRight,
  CheckCircle2,
  Clock,
  ExternalLink,
  Lock,
  RefreshCw,
  ShieldCheck,
  XCircle,
} from "lucide-react";
import { toast } from "sonner";
import { fetchPage, isSafeURL, postForm } from "../lib/api";
import type { BootstrapPayload, BuyerErrorData, CashierData } from "../lib/types";
import { cn } from "../lib/utils";
import { Badge } from "../components/ui/badge";
import { Button } from "../components/ui/button";
import { Card } from "../components/ui/card";
import { Separator } from "../components/ui/separator";
import { BrandMark, CopyButton, ThemeToggle } from "../components/ui/shared";

function pad(n: number) {
  return n < 10 ? "0" + n : String(n);
}

function splitDecimal(amount: string): [string, string] {
  const idx = amount.indexOf(".");
  if (idx < 0) return [amount, ""];
  return [amount.slice(0, idx), amount.slice(idx)];
}

/* ---- Stripe Checkout Left Summary Pane ---- */
function CheckoutSummaryPane({ data }: { data: CashierData }) {
  return (
    <aside className="stripe-canvas relative flex flex-col justify-between border-b border-border px-5 py-6 sm:px-8 lg:min-h-screen lg:border-r lg:border-b-0 lg:px-12 lg:py-12">
      <div className="mx-auto w-full max-w-md lg:ml-auto lg:mr-0">
        {/* Top brand bar */}
        <div className="flex items-center justify-between gap-3">
          <a
            href="/"
            className="inline-flex items-center gap-2.5 text-base font-bold tracking-tight text-foreground no-underline"
          >
            <BrandMark className="h-7 w-7 text-primary" />
            <span>LitePay</span>
            <Badge variant="default" className="text-[10px] font-semibold tracking-wide uppercase">
              Checkout
            </Badge>
          </a>
          <div className="lg:hidden">
            <ThemeToggle className="h-8 w-8" />
          </div>
        </div>

        {/* Hero Order Total */}
        <div className="mt-7 lg:mt-10">
          <div className="text-xs font-medium text-muted-foreground">
            {data.name || "支付订单"}
          </div>
          <div className="mt-1.5 flex items-baseline gap-2">
            <span className="font-mono-num text-4xl font-bold tracking-tight text-foreground">
              ${data.origin_money}
            </span>
            <span className="text-sm font-semibold text-muted-foreground">USD</span>
          </div>
          <div className="mt-2.5 inline-flex items-center gap-1.5 text-xs text-muted-foreground">
            <ShieldCheck className="h-3.5 w-3.5 text-[#00b894] dark:text-[#00d4b6]" />
            <span>交易所站内转账 · 0 网络手续费 · 自动到账核销</span>
          </div>
        </div>

        <Separator className="my-6" />

        {/* Line-item Metadata */}
        <dl className="space-y-4 text-xs">
          {data.name && (
            <div className="flex items-start justify-between gap-4">
              <dt className="shrink-0 text-muted-foreground">商品明细</dt>
              <dd className="text-right font-medium text-foreground break-words">{data.name}</dd>
            </div>
          )}
          <div className="flex items-center justify-between gap-4">
            <dt className="shrink-0 text-muted-foreground">折算汇率</dt>
            <dd className="font-mono-num font-medium text-foreground">1 USDT / USDC = 1 USD</dd>
          </div>
          <div className="flex items-center justify-between gap-4">
            <dt className="shrink-0 text-muted-foreground">创建时间</dt>
            <dd className="font-mono-num text-muted-foreground">{data.created_at}</dd>
          </div>
          {data.expired_at && (
            <div className="flex items-center justify-between gap-4">
              <dt className="shrink-0 text-muted-foreground">付款截止</dt>
              <dd className="font-mono-num text-muted-foreground">{data.expired_at}</dd>
            </div>
          )}
        </dl>

        <Separator className="my-6" />

        {/* Order Numbers */}
        <div className="space-y-2.5">
          <div className="rounded-lg border border-border bg-card/80 px-3 py-2">
            <div className="text-[11px] text-muted-foreground">商户订单号</div>
            <div className="mt-1 flex items-center justify-between gap-2">
              <span className="min-w-0 truncate font-mono-num text-xs font-medium text-foreground select-all">
                {data.out_trade_no}
              </span>
              <CopyButton value={data.out_trade_no} size="xs" variant="ghost" />
            </div>
          </div>

          <div className="rounded-lg border border-border bg-card/80 px-3 py-2">
            <div className="text-[11px] text-muted-foreground">网关流水号</div>
            <div className="mt-1 flex items-center justify-between gap-2">
              <span className="min-w-0 truncate font-mono-num text-xs font-medium text-foreground select-all">
                {data.trade_no}
              </span>
              <CopyButton value={data.trade_no} size="xs" variant="ghost" />
            </div>
          </div>
        </div>

        {/* Merchant Note */}
        {data.note && (
          <div className="mt-5 rounded-lg border border-border/80 bg-card/60 px-3.5 py-2.5 text-xs leading-relaxed text-muted-foreground">
            {data.note}
          </div>
        )}
      </div>

      {/* Bottom Trust Footer */}
      <div className="mx-auto mt-8 hidden w-full max-w-md items-center justify-between text-[11px] text-muted-foreground lg:ml-auto lg:mr-0 lg:flex">
        <span className="inline-flex items-center gap-1.5">
          <Lock className="h-3 w-3" />
          <span>Powered by LitePay Gateway</span>
        </span>
        <span>实时链下/站内自动对账</span>
      </div>
    </aside>
  );
}

/* ---- Main Cashier View ---- */
export function CashierView({
  initial,
  onBootstrap,
}: {
  initial: CashierData;
  onBootstrap: (payload: BootstrapPayload) => void;
}) {
  const [data, setData] = useState<CashierData>(initial);
  const [remain, setRemain] = useState<number>(Math.max(0, initial.remain_seconds));
  const [selectedProvider, setSelectedProvider] = useState<string>(() => {
    if (!initial.needs_provider) return initial.provider;
    const enabled = (initial.providers || []).filter((p) => p.enabled);
    const current = enabled.find((p) => p.selected);
    return current?.key || enabled[0]?.key || "";
  });
  const [submitting, setSubmitting] = useState(false);
  const [statusBanner, setStatusBanner] = useState<string | null>(null);
  const [formError, setFormError] = useState<string | null>(null);
  const deadlineRef = useRef<number>(Date.now() + Math.max(0, initial.remain_seconds) * 1000);
  const finishedRef = useRef(false);

  useEffect(() => {
    setData(initial);
    setRemain(Math.max(0, initial.remain_seconds));
    deadlineRef.current = Date.now() + Math.max(0, initial.remain_seconds) * 1000;
    finishedRef.current = false;
    setFormError(null);
    if (!initial.needs_provider) {
      setSelectedProvider(initial.provider);
    } else {
      const enabled = (initial.providers || []).filter((p) => p.enabled);
      const current = enabled.find((p) => p.selected);
      setSelectedProvider(current?.key || enabled[0]?.key || "");
    }
  }, [initial]);

  const reloadOrder = useCallback(
    async (query = "") => {
      const url = `/pay/${encodeURIComponent(data.trade_no)}${query}`;
      const res = await fetchPage(url);
      if (res.payload) {
        onBootstrap(res.payload);
      } else {
        window.location.href = url;
      }
    },
    [data.trade_no, onBootstrap]
  );

  // Countdown timer
  useEffect(() => {
    const id = window.setInterval(() => {
      if (finishedRef.current) return;
      const next = Math.max(0, Math.ceil((deadlineRef.current - Date.now()) / 1000));
      setRemain(next);
      if (next <= 0) {
        finishedRef.current = true;
        window.clearInterval(id);
        void reloadOrder();
      }
    }, 1000);
    return () => window.clearInterval(id);
  }, [reloadOrder]);

  // Real-time status polling on transfer stage
  const isTransferStage = !data.needs_provider && !data.needs_currency;
  useEffect(() => {
    if (!isTransferStage) return;
    let disposed = false;
    let runs = 0;
    let failures = 0;
    let retryUntil = 0;
    let timer: number | null = null;
    let activeController: AbortController | null = null;

    const schedule = (ms: number) => {
      if (disposed) return;
      if (timer !== null) window.clearTimeout(timer);
      timer = window.setTimeout(poll, ms);
    };

    const poll = async () => {
      if (disposed || finishedRef.current) return;
      const wait = retryUntil - Date.now();
      if (wait > 0) {
        schedule(wait);
        return;
      }
      const controller = new AbortController();
      activeController = controller;
      const timeoutId = window.setTimeout(() => controller.abort(), 8000);
      let retryAfter = 0;
      try {
        const res = await fetch(
          `/api/order/status?order_id=${encodeURIComponent(data.trade_no)}`,
          { cache: "no-store", signal: controller.signal }
        );
        if (!res.ok) {
          retryAfter = Math.min(
            120000,
            Math.max(0, Number(res.headers.get("Retry-After")) * 1000 || 0)
          );
          throw new Error("status unavailable");
        }
        const json = await res.json();
        if (!json || json.code !== 0 || !json.data) throw new Error("invalid status");
        const d = json.data;
        failures = 0;
        retryUntil = 0;
        runs++;
        if (typeof d.remain_seconds === "number") {
          const next = Math.max(0, d.remain_seconds);
          setRemain(next);
          deadlineRef.current = Date.now() + next * 1000;
        }
        if (
          d.status === "PAID" ||
          d.status === "EXPIRED" ||
          d.status === "CANCELED" ||
          d.payment_phase === "settling" ||
          (d.cancellation_review_status && d.cancellation_review_status !== "none") ||
          (d.provider &&
            (d.provider !== data.provider ||
              d.currency !== data.currency ||
              d.amount !== data.amount))
        ) {
          finishedRef.current = true;
          if (d.cancellation_review_status && d.cancellation_review_status !== "none") {
            setStatusBanner("检测到订单状态变更，正在载入核对结果…");
          } else if (d.status === "PAID") {
            setStatusBanner("款项已确认到账，正在切换至付款结果页…");
          }
          await reloadOrder();
          return;
        }
      } catch {
        if (!disposed) {
          failures = Math.min(failures + 1, 5);
          if (retryAfter > 0) retryUntil = Math.max(retryUntil, Date.now() + retryAfter);
        }
      } finally {
        window.clearTimeout(timeoutId);
      }
      if (!disposed && !finishedRef.current) {
        let delay = runs < 30 ? 3000 : runs < 120 ? 5000 : 10000;
        if (failures > 0) delay = Math.min(30000, delay * Math.pow(2, failures - 1));
        if (document.hidden) delay = Math.max(delay, 10000);
        schedule(delay);
      }
    };

    const onVisibility = () => {
      if (!document.hidden && !finishedRef.current) schedule(150);
    };
    document.addEventListener("visibilitychange", onVisibility);
    schedule(1800);
    return () => {
      disposed = true;
      if (timer !== null) window.clearTimeout(timer);
      activeController?.abort();
      document.removeEventListener("visibilitychange", onVisibility);
    };
  }, [isTransferStage, data.trade_no, data.provider, data.currency, data.amount, reloadOrder]);

  const activeProviderObj = useMemo(
    () => (data.providers || []).find((p) => p.key === selectedProvider),
    [data.providers, selectedProvider]
  );

  const handleSelectPayment = async (providerKey: string, currency: string) => {
    if (submitting) return;
    setSubmitting(true);
    setFormError(null);
    try {
      const res = await postForm("/api/order/payment", {
        trade_no: data.trade_no,
        provider: providerKey,
        currency,
      });
      if (res.status >= 200 && res.status < 300) {
        if (res.payload) {
          onBootstrap(res.payload);
        } else {
          await reloadOrder();
        }
        return;
      }
      const msg = res.data.message || "无法生成付款指令，请稍后重试或切换其他平台";
      setFormError(msg);
      toast.error(msg);
    } catch {
      const msg = "网络连接中断，请检查网络后重试";
      setFormError(msg);
      toast.error(msg);
    } finally {
      setSubmitting(false);
    }
  };

  const progressPct =
    data.total_seconds > 0
      ? Math.max(0, Math.min(100, Math.round((remain / data.total_seconds) * 100)))
      : 0;
  const mins = Math.floor(remain / 60);
  const secs = remain % 60;
  const isUrgent = remain > 0 && remain <= 120;
  const [intPart, fracPart] = splitDecimal(data.amount || "");

  return (
    <div className="min-h-screen bg-card lg:grid lg:grid-cols-12">
      {/* Left: Stripe Summary Pane (5 cols) */}
      <div className="lg:col-span-5">
        <CheckoutSummaryPane data={data} />
      </div>

      {/* Right: Crisp Payment Action Surface (7 cols) */}
      <main className="relative flex flex-col bg-card lg:col-span-7 lg:min-h-screen">
        {/* Top Stripe gradient progress bar */}
        <div className="h-1 w-full bg-secondary">
          <div
            className={cn(
              "h-full transition-all duration-1000 ease-linear",
              isUrgent ? "bg-destructive" : "stripe-mesh-bar"
            )}
            style={{ width: `${progressPct}%` }}
          />
        </div>

        {/* Desktop theme toggle top-right */}
        <div className="hidden justify-end px-8 pt-6 lg:flex">
          <ThemeToggle className="h-8 w-8" />
        </div>

        <div className="mx-auto flex w-full max-w-xl flex-1 flex-col justify-center px-5 py-7 sm:px-8 lg:py-8">
          <div className="animate-fade-up">
            {/* Stepper + Live Countdown */}
            <div className="flex flex-wrap items-center justify-between gap-3">
              <div className="flex items-center gap-2 text-xs font-medium">
                <span
                  className={cn(
                    "inline-flex h-5 w-5 items-center justify-center rounded-full text-[11px] font-bold",
                    !isTransferStage
                      ? "bg-primary text-primary-foreground"
                      : "bg-[#e6faf5] text-[#0b7a5a] dark:bg-[#00d4b6]/15 dark:text-[#4ef0d4]"
                  )}
                >
                  1
                </span>
                <span className={!isTransferStage ? "font-semibold text-foreground" : "text-muted-foreground"}>
                  选择渠道
                </span>
                <span className="text-border">/</span>
                <span
                  className={cn(
                    "inline-flex h-5 w-5 items-center justify-center rounded-full text-[11px] font-bold",
                    isTransferStage
                      ? "bg-primary text-primary-foreground"
                      : "bg-secondary text-muted-foreground"
                  )}
                >
                  2
                </span>
                <span className={isTransferStage ? "font-semibold text-foreground" : "text-muted-foreground"}>
                  站内转账
                </span>
              </div>

              <Badge
                variant={isUrgent ? "destructive" : "secondary"}
                className="font-mono-num px-3 py-1 text-xs"
              >
                <Clock className="h-3.5 w-3.5" />
                <span>
                  剩余 {pad(mins)}:{pad(secs)}
                </span>
              </Badge>
            </div>

            {/* Inline error banner */}
            {formError && (
              <div
                role="alert"
                className="mt-5 flex items-start gap-2.5 rounded-xl border border-destructive/25 bg-[#fff0f3] px-3.5 py-3 text-xs text-[#c01034] dark:bg-rose-500/12 dark:text-rose-200"
              >
                <AlertCircle className="mt-0.5 h-4 w-4 shrink-0" />
                <span>{formError}</span>
              </div>
            )}

            {/* STAGE 1: Choose Provider & Currency */}
            {!isTransferStage ? (
              <div className="mt-6 space-y-6">
                <div>
                  <h1 className="text-xl font-bold tracking-tight text-foreground">
                    选择收款交易所与币种
                  </h1>
                  <p className="mt-1 text-xs text-muted-foreground">
                    选择您持有 USDT / USDC 的交易所，系统将立即分配唯一精确尾差金额。
                  </p>
                </div>

                {/* Exchange 2x2 Selector Grid */}
                {data.needs_provider && (data.providers || []).length > 0 && (
                  <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
                    {(data.providers || []).map((p) => {
                      const active = selectedProvider === p.key;
                      const isOKX = p.key === "okx";
                      return (
                        <div key={p.key} className="flex flex-col">
                          <button
                            type="button"
                            disabled={!p.enabled || submitting}
                            onClick={() => setSelectedProvider(p.key)}
                            className={cn(
                              "group relative flex items-center gap-3 rounded-xl border p-3.5 text-left transition-all cursor-pointer",
                              !p.enabled && "cursor-not-allowed opacity-45",
                              active && p.enabled
                                ? "border-primary bg-accent/60 ring-2 ring-primary/20 dark:bg-primary/12"
                                : "border-border bg-card hover:border-slate-300 hover:bg-muted/40 dark:hover:border-white/20"
                            )}
                          >
                            <div className="flex h-10 w-10 shrink-0 items-center justify-center rounded-lg border border-border/80 bg-muted/60 p-1.5">
                              <img
                                src={p.logo}
                                alt={p.name}
                                className={cn("h-6 w-6 object-contain", isOKX && "brand-invert-dark")}
                              />
                            </div>
                            <div className="min-w-0 flex-1">
                              <div className="flex items-center gap-1.5">
                                <span className="text-sm font-semibold text-foreground">{p.name}</span>
                                {active && p.enabled && (
                                  <span className="h-2 w-2 rounded-full bg-primary" />
                                )}
                              </div>
                              <div className="mt-0.5 text-[11px] text-muted-foreground">
                                {p.enabled
                                  ? p.currencies.map((c) => c.currency).join(" · ")
                                  : "暂不可用"}
                              </div>
                              {p.enabled && p.has_success_rate && p.success_label && (
                                <div className="mt-0.5 text-[11px] font-medium text-[#0b7a5a] dark:text-[#4ef0d4]">
                                  {p.success_label}
                                </div>
                              )}
                            </div>
                          </button>
                          {p.enabled && p.register_url && isSafeURL(p.register_url) && (
                            <a
                              href={p.register_url}
                              target="_blank"
                              rel="noopener noreferrer"
                              className="mt-1.5 inline-flex items-center gap-1 self-start px-1 text-[11px] font-medium text-primary hover:underline"
                            >
                              <span>没有 {p.name} 账号？前往注册</span>
                              <ExternalLink className="h-3 w-3" />
                            </a>
                          )}
                        </div>
                      );
                    })}
                  </div>
                )}

                {/* Currency Action Surface */}
                <Card className="p-4">
                  <div className="flex items-center justify-between text-xs">
                    <span className="font-semibold text-foreground">
                      {activeProviderObj
                        ? `选择 ${activeProviderObj.name} 付款币种`
                        : "选择付款币种"}
                    </span>
                    <span className="font-mono-num text-[11px] text-muted-foreground">
                      1:1 锚定 USD
                    </span>
                  </div>
                  <div className="mt-3 grid grid-cols-1 gap-2.5 sm:grid-cols-2">
                    {(activeProviderObj?.currencies || data.currency_options || []).map((cur) => (
                      <Button
                        key={cur.currency}
                        type="button"
                        variant="default"
                        size="lg"
                        loading={submitting}
                        disabled={!cur.enabled || submitting}
                        onClick={() =>
                          handleSelectPayment(
                            activeProviderObj?.key || data.provider,
                            cur.currency
                          )
                        }
                        className="justify-between px-4"
                      >
                        <span className="flex items-center gap-2">
                          <img src={cur.icon} alt={cur.currency} className="h-5 w-5" />
                          <span className="font-bold">{cur.currency}</span>
                        </span>
                        <span className="inline-flex items-center gap-1 text-xs opacity-90">
                          去付款
                          <ArrowRight className="h-3.5 w-3.5" />
                        </span>
                      </Button>
                    ))}
                  </div>
                </Card>
              </div>
            ) : (
              /* STAGE 2: Active Transfer Instructions */
              <div className="mt-6 space-y-5">
                <div className="flex flex-wrap items-center justify-between gap-3">
                  <div>
                    <h1 className="text-xl font-bold tracking-tight text-foreground">
                      核对并完成站内转账
                    </h1>
                    <div className="mt-1.5 flex items-center gap-2">
                      <span className="inline-flex items-center gap-1.5 rounded-full border border-border bg-muted/60 px-2.5 py-0.5 text-xs font-semibold text-foreground">
                        {data.provider_logo && (
                          <img
                            src={data.provider_logo}
                            alt={data.provider_name}
                            className={cn(
                              "h-3.5 w-3.5 object-contain",
                              data.provider === "okx" && "brand-invert-dark"
                            )}
                          />
                        )}
                        {data.provider_name}
                      </span>
                      <Badge variant="default">{data.currency}</Badge>
                    </div>
                  </div>
                  {data.can_reselect && (
                    <Button
                      type="button"
                      variant="ghost"
                      size="sm"
                      onClick={() => reloadOrder("?reselect=1")}
                    >
                      <RefreshCw className="h-3.5 w-3.5" />
                      <span>更换方式</span>
                    </Button>
                  )}
                </div>

                {/* Exact Amount Hero Block */}
                <div className="rounded-2xl border border-primary/25 bg-accent/50 p-5 dark:border-primary/35 dark:bg-primary/10">
                  <div className="flex flex-col gap-4 sm:flex-row sm:items-center sm:justify-between">
                    <div>
                      <div className="text-xs font-semibold text-primary">
                        应付精确金额（务必包含小数）
                      </div>
                      <div className="mt-1.5 flex items-baseline gap-1.5">
                        <span className="font-mono-num text-4xl font-extrabold tracking-tight text-foreground">
                          {intPart}
                          {fracPart && (
                            <span className="text-primary">{fracPart}</span>
                          )}
                        </span>
                        <span className="text-sm font-bold text-muted-foreground">
                          {data.currency}
                        </span>
                      </div>
                    </div>
                    <CopyButton
                      value={data.amount}
                      label="复制应付金额"
                      variant="default"
                      size="lg"
                    />
                  </div>
                </div>

                {/* Receiver UID Block */}
                {data.has_payee && (
                  <Card className="p-4">
                    <div className="flex flex-col gap-3 sm:flex-row sm:items-center sm:justify-between">
                      <div>
                        <div className="text-xs font-medium text-muted-foreground">
                          {data.provider_name} 收款 UID
                        </div>
                        <div className="mt-1 font-mono-num text-2xl font-bold tracking-wider text-foreground select-all">
                          {data.uid}
                        </div>
                      </div>
                      <CopyButton
                        value={data.uid}
                        label="复制收款 UID"
                        variant="outline"
                        size="default"
                      />
                    </div>
                  </Card>
                )}

                {/* Precision Transfer Callout */}
                <div className="flex items-start gap-2.5 rounded-xl border border-[#f5a623]/35 bg-[#fff7e6] px-4 py-3 text-xs leading-relaxed text-[#7c4700] dark:border-amber-500/25 dark:bg-amber-500/10 dark:text-amber-200">
                  <AlertTriangle className="mt-0.5 h-4 w-4 shrink-0 text-[#d97706] dark:text-amber-400" />
                  <div>
                    请在 <strong>{data.provider_name}</strong> App 中选择「
                    <strong>站内转账 / 内部转账</strong>」，向上述 UID 转入完整金额{" "}
                    <strong className="font-mono-num">
                      {data.amount} {data.currency}
                    </strong>
                    。多转或少转均无法自动核销。
                  </div>
                </div>

                {/* Live Listening Radar */}
                <div className="flex items-center gap-3 rounded-xl border border-border bg-muted/50 px-4 py-3 text-xs text-muted-foreground">
                  <span className="relative flex h-2.5 w-2.5 shrink-0">
                    <span className="absolute inline-flex h-full w-full animate-ping rounded-full bg-[#00b894] opacity-75" />
                    <span className="relative inline-flex h-2.5 w-2.5 rounded-full bg-[#00b894]" />
                  </span>
                  <span>
                    {statusBanner ||
                      "正在实时监听交易所站内到账流水，确认后页面将自动刷新；如已转账，请勿重复支付。"}
                  </span>
                </div>
              </div>
            )}
          </div>
        </div>
      </main>
    </div>
  );
}

/* ---- Result View (Paid / Settling / Expired / Canceled / Review) ---- */
export function ResultView({
  initial,
  onBootstrap,
}: {
  initial: CashierData;
  onBootstrap: (payload: BootstrapPayload) => void;
}) {
  const [data, setData] = useState<CashierData>(initial);
  const [redirectCountdown, setRedirectCountdown] = useState<number | null>(null);

  useEffect(() => {
    setData(initial);
  }, [initial]);

  useEffect(() => {
    if (!data.settlement_pending) return;
    let active = true;
    const tick = async () => {
      try {
        const res = await fetchPage(`/pay/${encodeURIComponent(data.trade_no)}`);
        if (active && res.payload) onBootstrap(res.payload);
      } catch {
        // retry next tick
      }
    };
    const id = window.setInterval(tick, 4000);
    return () => {
      active = false;
      window.clearInterval(id);
    };
  }, [data.settlement_pending, data.trade_no, onBootstrap]);

  const isCleanPaid =
    data.status === "PAID" &&
    !data.cancellation_review &&
    !data.settlement_pending &&
    !data.merchant_review;

  useEffect(() => {
    if (!isCleanPaid || !isSafeURL(data.return_url)) return;
    setRedirectCountdown(3);
    const id = window.setInterval(() => {
      setRedirectCountdown((prev) => {
        if (prev === null) return null;
        if (prev <= 1) {
          window.clearInterval(id);
          window.location.href = data.return_url;
          return 0;
        }
        return prev - 1;
      });
    }, 1000);
    return () => window.clearInterval(id);
  }, [isCleanPaid, data.return_url]);

  let heading = "付款结果";
  let subtitle = "";
  let tone: "success" | "warning" | "info" | "destructive" | "secondary" = "secondary";
  let Icon = CheckCircle2;

  if (data.cancellation_review) {
    if (data.refund_recheck) {
      heading = "退款凭证需重新核对";
      subtitle = "网关正在复核此订单的历史退款记录，请联系商户确认最新退款进度。";
      tone = "warning";
      Icon = AlertTriangle;
    } else if (data.refund_recorded) {
      heading = "退款凭证已登记";
      subtitle = "商户已登记原路退款凭证，请查收原付款交易所账户的实际到账情况。";
      tone = "success";
      Icon = CheckCircle2;
    } else {
      heading = "转账待商户核对";
      subtitle = "订单关闭后检测到您的到账记录，已自动转交商户人工核对退款。";
      tone = "warning";
      Icon = AlertTriangle;
    }
  } else if (data.settlement_pending) {
    heading = "正在核对到账";
    subtitle = "付款窗口已结束，系统正在完成最后一轮交易所流水核对，请勿关闭页面。";
    tone = "info";
    Icon = Clock;
  } else if (data.status === "PAID") {
    heading = data.merchant_review ? "款项已到账 · 待商户确认" : "款项已到账";
    subtitle = data.merchant_review
      ? "网关已确认收款，正在等待商城服务完成发货回调。"
      : "商城已收到付款通知，商品交付进度请以商城订单为准。";
    tone = "success";
    Icon = CheckCircle2;
  } else if (data.status === "CANCELED") {
    heading = "订单已取消";
    subtitle = "此订单已被关闭，请勿再向收款账号转账。";
    tone = "destructive";
    Icon = XCircle;
  } else {
    heading = "订单已过期";
    subtitle = "已超过付款有效期，如需购买请返回商城重新下单。";
    tone = "secondary";
    Icon = Clock;
  }

  const iconWrap =
    tone === "success"
      ? "bg-[#e6faf5] text-[#0b7a5a] dark:bg-[#00d4b6]/15 dark:text-[#4ef0d4]"
      : tone === "warning"
        ? "bg-[#fff7e6] text-[#9a5b00] dark:bg-amber-500/15 dark:text-amber-300"
        : tone === "info"
          ? "bg-[#ebf5ff] text-[#005bb5] dark:bg-sky-500/15 dark:text-sky-300"
          : tone === "destructive"
            ? "bg-[#fff0f3] text-[#c01034] dark:bg-rose-500/15 dark:text-rose-300"
            : "bg-secondary text-muted-foreground";

  return (
    <div className="min-h-screen bg-card lg:grid lg:grid-cols-12">
      <div className="lg:col-span-5">
        <CheckoutSummaryPane data={data} />
      </div>

      <main className="relative flex flex-col bg-card lg:col-span-7 lg:min-h-screen">
        <div
          className={cn(
            "h-1 w-full",
            tone === "success"
              ? "bg-[#00b894]"
              : tone === "destructive"
                ? "bg-destructive"
                : "stripe-mesh-bar"
          )}
        />
        <div className="hidden justify-end px-8 pt-6 lg:flex">
          <ThemeToggle className="h-8 w-8" />
        </div>

        <div className="mx-auto flex w-full max-w-lg flex-1 flex-col justify-center px-5 py-10 sm:px-8">
          <Card className="animate-fade-up p-7 sm:p-8">
            <div className={cn("inline-flex h-12 w-12 items-center justify-center rounded-2xl", iconWrap)}>
              <Icon className="h-6 w-6" />
            </div>

            <h1 className="mt-5 text-2xl font-bold tracking-tight text-foreground">{heading}</h1>
            <p className="mt-2 text-sm leading-relaxed text-muted-foreground">{subtitle}</p>

            {(data.amount || (data.review_amounts && data.review_amounts.length > 0)) && (
              <div className="mt-6 rounded-xl border border-border bg-muted/50 p-4">
                <div className="text-xs text-muted-foreground">
                  {data.cancellation_review ? "核对到账金额" : "到账金额"}
                </div>
                {data.review_amounts && data.review_amounts.length > 0 ? (
                  <div className="mt-1 flex flex-wrap gap-2">
                    {data.review_amounts.map((amt, i) => (
                      <span key={i} className="font-mono-num text-xl font-bold text-foreground">
                        {amt}
                      </span>
                    ))}
                  </div>
                ) : (
                  <div className="mt-1 flex items-baseline gap-1.5">
                    <span className="font-mono-num text-2xl font-bold text-foreground">
                      {data.amount}
                    </span>
                    <span className="text-xs font-semibold text-muted-foreground">
                      {data.currency}
                    </span>
                  </div>
                )}
              </div>
            )}

            {isSafeURL(data.return_url) && (
              <div className="mt-6 flex flex-wrap items-center gap-3">
                <Button asChild size="lg">
                  <a href={data.return_url}>
                    <span>返回商城</span>
                    <ArrowRight className="h-4 w-4" />
                  </a>
                </Button>
                {redirectCountdown !== null && redirectCountdown > 0 && (
                  <span className="text-xs text-muted-foreground">
                    {redirectCountdown} 秒后自动跳转…
                  </span>
                )}
              </div>
            )}
          </Card>
        </div>
      </main>
    </div>
  );
}

/* ---- Buyer Error View ---- */
export function BuyerErrorView({ data }: { data: BuyerErrorData }) {
  return (
    <div className="stripe-canvas flex min-h-screen flex-col">
      <header className="mx-auto flex w-full max-w-4xl items-center justify-between px-5 py-5">
        <a
          href="/"
          className="inline-flex items-center gap-2.5 text-base font-bold tracking-tight text-foreground no-underline"
        >
          <BrandMark className="h-7 w-7 text-primary" />
          <span>LitePay</span>
        </a>
        <ThemeToggle className="h-8 w-8" />
      </header>

      <main className="mx-auto flex w-full max-w-md flex-1 items-center px-5 pb-16">
        <Card className="animate-fade-up w-full overflow-hidden">
          <div className="h-1 w-full bg-destructive" />
          <div className="p-7">
            <div className="inline-flex h-11 w-11 items-center justify-center rounded-xl bg-[#fff0f3] text-[#c01034] dark:bg-rose-500/15 dark:text-rose-300">
              <AlertTriangle className="h-5 w-5" />
            </div>
            <h1 className="mt-4 text-lg font-bold text-foreground">
              {data.title || "暂时无法收款"}
            </h1>
            <p className="mt-2 text-sm leading-relaxed text-muted-foreground">{data.detail}</p>
            {data.can_reselect && data.trade_no && (
              <div className="mt-5">
                <Button asChild size="default">
                  <a href={`/pay/${encodeURIComponent(data.trade_no)}?reselect=1`}>
                    <RefreshCw className="h-3.5 w-3.5" />
                    <span>切换其他可用交易所</span>
                  </a>
                </Button>
              </div>
            )}
          </div>
        </Card>
      </main>
    </div>
  );
}
