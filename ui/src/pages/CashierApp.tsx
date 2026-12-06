import React, { useCallback, useEffect, useMemo, useRef, useState } from "react";
import {
  AlertCircle,
  AlertTriangle,
  ArrowLeft,
  ArrowRight,
  CheckCircle2,
  Clock,
  ExternalLink,
  RefreshCw,
  ShieldCheck,
  XCircle,
} from "lucide-react";
import { fetchPage, isSafeURL, postForm } from "../lib/api";
import type { BootstrapPayload, BuyerErrorData, CashierData } from "../lib/types";
import { Badge, BrandMark, Button, Card, cn, CopyButton, ThemeToggle, useToast } from "../components/ui";

function pad(n: number) {
  return n < 10 ? "0" + n : String(n);
}

function splitDecimal(amount: string): [string, string] {
  const idx = amount.indexOf(".");
  if (idx < 0) return [amount, ""];
  return [amount.slice(0, idx), amount.slice(idx)];
}

function BuyerHeader() {
  return (
    <header className="flex items-center justify-between gap-3 py-5">
      <div className="flex items-center gap-3">
        <a
          href="/"
          className="inline-flex items-center gap-2.5 text-lg font-bold tracking-tight text-slate-900 no-underline dark:text-white"
        >
          <BrandMark className="h-7 w-7 text-emerald-600 dark:text-emerald-400" />
          <span>LitePay</span>
        </a>
        <span className="h-4 w-px bg-slate-200 dark:bg-white/12" />
        <span className="text-sm font-medium text-slate-500 dark:text-slate-400">收银台</span>
      </div>
      <div className="flex items-center gap-2.5">
        <span className="hidden items-center gap-1.5 rounded-full border border-slate-200/80 bg-white/80 px-3 py-1 text-xs font-medium text-slate-600 shadow-2xs sm:inline-flex dark:border-white/10 dark:bg-white/5 dark:text-slate-300">
          <ShieldCheck className="h-3.5 w-3.5 text-emerald-600 dark:text-emerald-400" />
          交易所站内转账
        </span>
        <ThemeToggle />
      </div>
    </header>
  );
}

function OrderReceipt({ data }: { data: CashierData }) {
  const toast = useToast();
  const onCopyErr = () => toast.push("error", "未能复制，请手动选中内容复制");

  return (
    <aside className="rounded-2xl border border-slate-200/80 bg-white/90 p-5 shadow-sm shadow-slate-900/4 backdrop-blur-sm dark:border-white/8 dark:bg-[#0d121d]/90">
      <div className="flex items-center justify-between">
        <h2 className="text-xs font-semibold tracking-wider text-slate-500 uppercase dark:text-slate-400">
          订单摘要
        </h2>
        <span className="rounded-md border border-slate-200 bg-slate-50 px-2 py-0.5 font-mono text-[11px] font-semibold text-slate-600 dark:border-white/10 dark:bg-white/5 dark:text-slate-300">
          USD
        </span>
      </div>

      <div className="mt-4 border-b border-dashed border-slate-200 pb-4 dark:border-white/10">
        <div className="text-xs text-slate-500 dark:text-slate-400">订单金额</div>
        <div className="mt-1 flex items-baseline gap-1.5">
          <span className="tabular text-3xl font-bold tracking-tight text-slate-900 dark:text-white">
            {data.origin_money}
          </span>
          <span className="text-sm font-medium text-slate-500 dark:text-slate-400">USD</span>
        </div>
      </div>

      <dl className="mt-4 space-y-3.5 text-xs">
        {data.name && (
          <div className="flex items-start justify-between gap-3">
            <dt className="shrink-0 text-slate-500 dark:text-slate-400">商品名称</dt>
            <dd className="text-right font-medium text-slate-900 break-all dark:text-slate-100">
              {data.name}
            </dd>
          </div>
        )}
        <div className="flex items-start justify-between gap-3">
          <dt className="shrink-0 text-slate-500 dark:text-slate-400">创建时间</dt>
          <dd className="text-right font-mono text-slate-700 dark:text-slate-300">{data.created_at}</dd>
        </div>
        <div className="space-y-1.5 pt-1">
          <dt className="text-slate-500 dark:text-slate-400">商户订单号</dt>
          <dd className="flex items-center justify-between gap-2 rounded-lg border border-slate-200/70 bg-slate-50/80 px-2.5 py-1.5 dark:border-white/8 dark:bg-white/4">
            <span className="min-w-0 truncate font-mono text-[11px] text-slate-700 select-all dark:text-slate-200">
              {data.out_trade_no}
            </span>
            <CopyButton
              value={data.out_trade_no}
              size="xs"
              variant="ghost"
              onError={onCopyErr}
            />
          </dd>
        </div>
        <div className="space-y-1.5">
          <dt className="text-slate-500 dark:text-slate-400">网关订单号</dt>
          <dd className="flex items-center justify-between gap-2 rounded-lg border border-slate-200/70 bg-slate-50/80 px-2.5 py-1.5 dark:border-white/8 dark:bg-white/4">
            <span className="min-w-0 truncate font-mono text-[11px] text-slate-700 select-all dark:text-slate-200">
              {data.trade_no}
            </span>
            <CopyButton value={data.trade_no} size="xs" variant="ghost" onError={onCopyErr} />
          </dd>
        </div>
      </dl>
    </aside>
  );
}

export function CashierView({
  initial,
  onBootstrap,
}: {
  initial: CashierData;
  onBootstrap: (payload: BootstrapPayload) => void;
}) {
  const toast = useToast();
  const [data, setData] = useState<CashierData>(initial);
  const [remain, setRemain] = useState<number>(Math.max(0, initial.remain_seconds));
  const [selectedProvider, setSelectedProvider] = useState<string>(() => {
    if (!initial.needs_provider) return initial.provider;
    const enabled = (initial.providers || []).filter((p) => p.enabled);
    const current = enabled.find((p) => p.selected);
    if (current) return current.key;
    return enabled[0]?.key || "";
  });
  const [submitting, setSubmitting] = useState(false);
  const [errorMsg, setErrorMsg] = useState("");
  const [statusBanner, setStatusBanner] = useState(
    "正在实时监听交易所到账流水，确认后页面将自动更新；如已转账，请勿重复付款。"
  );
  const deadlineRef = useRef(Date.now() + Math.max(0, initial.remain_seconds) * 1000);
  const finishedRef = useRef(false);

  useEffect(() => {
    setData(initial);
    setRemain(Math.max(0, initial.remain_seconds));
    deadlineRef.current = Date.now() + Math.max(0, initial.remain_seconds) * 1000;
    finishedRef.current = false;
    if (initial.needs_provider) {
      const enabled = (initial.providers || []).filter((p) => p.enabled);
      const current = enabled.find((p) => p.selected);
      setSelectedProvider(current?.key || enabled[0]?.key || "");
    } else {
      setSelectedProvider(initial.provider);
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
        reloadOrder();
      }
    }, 1000);
    return () => window.clearInterval(id);
  }, [reloadOrder]);

  // Real-time status polling when transfer details are displayed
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
        const res = await fetch(`/api/order/status?order_id=${encodeURIComponent(data.trade_no)}`, {
          cache: "no-store",
          signal: controller.signal,
        });
        if (!res.ok) {
          retryAfter = Math.min(120000, Math.max(0, Number(res.headers.get("Retry-After")) * 1000 || 0));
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
        if (activeController === controller) activeController = null;
        if (!disposed && !finishedRef.current) {
          let delay = document.hidden ? 15000 : runs < 15 ? 2000 : 5000;
          if (failures) delay = Math.max(delay, Math.min(30000, 2000 * Math.pow(2, failures)));
          const waitRetry = Math.max(0, retryUntil - Date.now());
          schedule(Math.max(delay, waitRetry) + Math.random() * 400);
        }
      }
    };

    const onVisibility = () => {
      if (!document.hidden && !disposed && !finishedRef.current) {
        if (timer !== null) window.clearTimeout(timer);
        poll();
      }
    };
    document.addEventListener("visibilitychange", onVisibility);
    poll();
    return () => {
      disposed = true;
      if (timer !== null) window.clearTimeout(timer);
      activeController?.abort();
      document.removeEventListener("visibilitychange", onVisibility);
    };
  }, [isTransferStage, data.trade_no, data.provider, data.currency, data.amount, reloadOrder]);

  const activeProviderObj = useMemo(() => {
    if (!data.providers) return undefined;
    return data.providers.find((p) => p.key === selectedProvider && p.enabled);
  }, [data.providers, selectedProvider]);

  const handleSelectCurrency = async (providerKey: string, currency: string) => {
    if (submitting || finishedRef.current) return;
    setSubmitting(true);
    setErrorMsg("");
    try {
      const res = await postForm("/api/order/payment", {
        trade_no: data.trade_no,
        provider: providerKey,
        currency,
      });
      const raw = res.data as any;
      if (res.status === 200 && raw && raw.code === 0) {
        window.history.replaceState(null, "", `/pay/${encodeURIComponent(data.trade_no)}`);
        await reloadOrder();
        return;
      }
      const msg = raw?.msg || raw?.message || "保存付款方式失败，请刷新重试";
      setErrorMsg(msg);
      toast.push("error", msg);
    } catch {
      setErrorMsg("网络请求中断，正在刷新核对订单状态…");
      await reloadOrder();
    } finally {
      setSubmitting(false);
    }
  };

  const pct = data.total_seconds > 0 ? Math.max(0, Math.min(100, (remain / data.total_seconds) * 100)) : 0;
  const urgent = remain <= 60;
  const [amtInt, amtDec] = splitDecimal(data.amount || "");

  return (
    <div className="mx-auto max-w-5xl px-4 pb-12 sm:px-6">
      <BuyerHeader />

      {/* Mobile compact amount strip */}
      <div className="mb-4 flex items-center justify-between rounded-2xl border border-slate-200/80 bg-white px-4 py-3 shadow-2xs lg:hidden dark:border-white/8 dark:bg-[#0e131e]">
        <span className="text-xs font-medium text-slate-500 dark:text-slate-400">订单金额</span>
        <div className="flex items-baseline gap-1.5">
          <strong className="tabular text-xl font-bold text-slate-900 dark:text-white">
            {data.origin_money}
          </strong>
          <span className="text-xs text-slate-500 dark:text-slate-400">USD</span>
        </div>
      </div>

      <main className="grid items-start gap-6 lg:grid-cols-[20rem_minmax(0,1fr)]">
        {/* Left: Order Receipt (moves below on mobile) */}
        <div className="order-2 lg:order-1">
          <OrderReceipt data={data} />
        </div>

        {/* Right: Payment Workbench */}
        <Card className="animate-fade-up order-1 overflow-hidden lg:order-2">
          {/* Top accent progress line */}
          <div className="h-1 w-full bg-slate-100 dark:bg-white/6">
            <div
              className={cn(
                "h-full transition-all duration-500",
                urgent ? "bg-rose-500" : "bg-emerald-500"
              )}
              style={{ width: `${pct}%` }}
            />
          </div>

          <div className="p-5 sm:p-7">
            {/* Stepper + Countdown */}
            <div className="flex flex-wrap items-center justify-between gap-3">
              <ol className="flex items-center gap-2 text-xs font-medium">
                <li
                  className={cn(
                    "inline-flex items-center gap-1.5",
                    data.needs_provider
                      ? "text-emerald-700 dark:text-emerald-400"
                      : "text-slate-700 dark:text-slate-300"
                  )}
                >
                  <span
                    className={cn(
                      "inline-flex h-5 w-5 items-center justify-center rounded-full text-[11px] font-bold",
                      data.needs_provider
                        ? "bg-emerald-600 text-white dark:bg-emerald-500 dark:text-slate-950"
                        : "bg-emerald-100 text-emerald-700 dark:bg-emerald-500/20 dark:text-emerald-300"
                    )}
                  >
                    1
                  </span>
                  <span>平台与币种</span>
                </li>
                <span className="text-slate-300 dark:text-slate-600">/</span>
                <li
                  className={cn(
                    "inline-flex items-center gap-1.5",
                    isTransferStage
                      ? "text-emerald-700 dark:text-emerald-400"
                      : "text-slate-400 dark:text-slate-500"
                  )}
                >
                  <span
                    className={cn(
                      "inline-flex h-5 w-5 items-center justify-center rounded-full text-[11px] font-bold",
                      isTransferStage
                        ? "bg-emerald-600 text-white dark:bg-emerald-500 dark:text-slate-950"
                        : "bg-slate-100 text-slate-500 dark:bg-white/8 dark:text-slate-400"
                    )}
                  >
                    2
                  </span>
                  <span>站内转账</span>
                </li>
              </ol>

              <div
                className={cn(
                  "inline-flex items-center gap-1.5 rounded-full border px-3 py-1 text-xs font-medium",
                  urgent
                    ? "border-rose-200 bg-rose-50 text-rose-700 dark:border-rose-500/30 dark:bg-rose-500/12 dark:text-rose-300"
                    : "border-slate-200 bg-slate-50 text-slate-600 dark:border-white/10 dark:bg-white/5 dark:text-slate-300"
                )}
              >
                <Clock className="h-3.5 w-3.5" />
                <span>剩余</span>
                <strong className="font-mono text-sm font-bold">
                  {pad(Math.floor(remain / 60))}:{pad(remain % 60)}
                </strong>
              </div>
            </div>

            {errorMsg && (
              <div
                role="alert"
                className="mt-4 flex items-start gap-2.5 rounded-xl border border-rose-200 bg-rose-50/90 px-4 py-3 text-sm text-rose-700 dark:border-rose-500/25 dark:bg-rose-500/10 dark:text-rose-300"
              >
                <AlertCircle className="mt-0.5 h-4 w-4 shrink-0" />
                <span>{errorMsg}</span>
              </div>
            )}

            {/* STAGE 1: Choose Provider + Currency inline */}
            {data.needs_provider && (
              <div className="mt-5">
                <h1 className="text-xl font-bold tracking-tight text-slate-900 sm:text-2xl dark:text-white">
                  选择付款方式
                </h1>
                <p className="mt-1.5 text-sm text-slate-500 dark:text-slate-400">
                  选择存有 USDT / USDC 的交易所，点击币种即刻生成精准转账金额。
                </p>

                <div className="mt-5 grid gap-3 sm:grid-cols-2">
                  {(data.providers || []).map((p) => {
                    const active = p.key === selectedProvider && p.enabled;
                    return (
                      <div key={p.key} className="flex flex-col">
                        <button
                          type="button"
                          disabled={!p.enabled || submitting}
                          onClick={() => {
                            setErrorMsg("");
                            setSelectedProvider(p.key);
                          }}
                          className={cn(
                            "group flex items-center gap-3.5 rounded-xl border p-3.5 text-left transition-all cursor-pointer",
                            active
                              ? "border-emerald-500 bg-emerald-50/60 ring-2 ring-emerald-500/20 dark:border-emerald-400 dark:bg-emerald-500/10 dark:ring-emerald-400/20"
                              : p.enabled
                                ? "border-slate-200 bg-white hover:border-slate-300 hover:bg-slate-50 dark:border-white/10 dark:bg-white/3 dark:hover:border-white/20 dark:hover:bg-white/6"
                                : "cursor-not-allowed border-slate-200/60 bg-slate-50/70 opacity-55 dark:border-white/6 dark:bg-white/2"
                          )}
                        >
                          <div className="flex h-10 w-10 shrink-0 items-center justify-center rounded-xl border border-slate-200/80 bg-white p-2 shadow-2xs dark:border-white/10 dark:bg-white/6">
                            <img
                              src={p.logo}
                              alt=""
                              className={cn("h-6 w-6 object-contain", !p.enabled && "grayscale")}
                            />
                          </div>
                          <div className="min-w-0 flex-1">
                            <div className="flex items-center gap-2">
                              <span className="font-semibold text-slate-900 dark:text-white">
                                {p.name}
                              </span>
                              {p.selected && <Badge tone="emerald">当前</Badge>}
                            </div>
                            <div className="mt-0.5 flex flex-wrap items-center gap-x-2 text-xs text-slate-500 dark:text-slate-400">
                              {p.enabled ? (
                                <>
                                  <span>{p.currencies.map((c) => c.currency).join(" / ")}</span>
                                  {p.has_success_rate && (
                                    <span className="font-medium text-emerald-600 dark:text-emerald-400">
                                      · {p.success_label}
                                    </span>
                                  )}
                                </>
                              ) : (
                                <span>暂不可用</span>
                              )}
                            </div>
                          </div>
                        </button>
                        {p.register_url && (
                          <a
                            href={p.register_url}
                            target="_blank"
                            rel="noopener noreferrer"
                            className="mt-1.5 inline-flex items-center gap-1 self-start pl-1 text-xs font-medium text-emerald-600 hover:text-emerald-700 dark:text-emerald-400 dark:hover:text-emerald-300"
                          >
                            <span>没有 {p.name} 账号？前往注册</span>
                            <ExternalLink className="h-3 w-3" />
                          </a>
                        )}
                      </div>
                    );
                  })}
                </div>

                {/* Instant currency cards for selected exchange */}
                {activeProviderObj && (
                  <div className="mt-6 rounded-xl border border-slate-200/80 bg-slate-50/80 p-4 dark:border-white/8 dark:bg-white/3">
                    <div className="flex items-center justify-between text-xs font-semibold text-slate-600 dark:text-slate-300">
                      <span>选择 {activeProviderObj.name} 付款币种</span>
                      <span className="font-normal text-slate-400">1:1 锚定 USD</span>
                    </div>
                    <div className="mt-3 grid gap-3 sm:grid-cols-2">
                      {activeProviderObj.currencies.map((coin) => (
                        <Button
                          key={coin.currency}
                          variant="outline"
                          size="lg"
                          loading={submitting}
                          disabled={!coin.enabled || submitting}
                          onClick={() => handleSelectCurrency(activeProviderObj.key, coin.currency)}
                          className="h-14 justify-between rounded-xl border-slate-200/90 bg-white px-4 hover:border-emerald-500 hover:bg-emerald-50/50 dark:border-white/12 dark:bg-[#111725] dark:hover:border-emerald-400 dark:hover:bg-emerald-500/10"
                        >
                          <span className="flex items-center gap-3">
                            <img src={coin.icon} alt="" className="h-7 w-7 object-contain" />
                            <span className="text-base font-bold text-slate-900 dark:text-white">
                              {coin.currency}
                            </span>
                          </span>
                          <span className="inline-flex items-center gap-1 text-xs font-medium text-emerald-600 dark:text-emerald-400">
                            立即付款
                            <ArrowRight className="h-4 w-4" />
                          </span>
                        </Button>
                      ))}
                    </div>
                  </div>
                )}
              </div>
            )}

            {/* STAGE 2 fallback: direct ?provider= link */}
            {!data.needs_provider && data.needs_currency && (
              <div className="mt-5">
                <div className="inline-flex items-center gap-2 rounded-full border border-slate-200 bg-slate-50 px-3 py-1 text-xs font-semibold text-slate-700 dark:border-white/10 dark:bg-white/5 dark:text-slate-200">
                  {data.provider_logo && <img src={data.provider_logo} alt="" className="h-4 w-4" />}
                  <span>{data.provider_name}</span>
                </div>
                <h1 className="mt-3 text-xl font-bold tracking-tight text-slate-900 dark:text-white">
                  选择付款币种
                </h1>
                <div className="mt-5 grid gap-3 sm:grid-cols-2">
                  {(data.currency_options || []).map((coin) => (
                    <Button
                      key={coin.currency}
                      variant="outline"
                      size="lg"
                      loading={submitting}
                      disabled={!coin.enabled || submitting}
                      onClick={() => handleSelectCurrency(data.provider, coin.currency)}
                      className="h-14 justify-between rounded-xl px-4"
                    >
                      <span className="flex items-center gap-3">
                        <img src={coin.icon} alt="" className="h-7 w-7 object-contain" />
                        <span className="text-base font-bold">{coin.currency}</span>
                      </span>
                      <ArrowRight className="h-4 w-4 text-emerald-600 dark:text-emerald-400" />
                    </Button>
                  ))}
                </div>
                <Button
                  variant="ghost"
                  size="sm"
                  className="mt-4"
                  onClick={() => reloadOrder("?reselect=1")}
                >
                  <ArrowLeft className="h-4 w-4" />
                  返回平台列表
                </Button>
              </div>
            )}

            {/* STAGE 3: Precision Transfer Workbench */}
            {isTransferStage && (
              <div className="mt-5">
                <div className="flex flex-wrap items-center justify-between gap-2">
                  <div>
                    <h1 className="text-xl font-bold tracking-tight text-slate-900 sm:text-2xl dark:text-white">
                      核对并转账
                    </h1>
                    <div className="mt-2 inline-flex items-center gap-2 rounded-full border border-slate-200/80 bg-slate-50 px-3 py-1 text-xs font-semibold text-slate-700 dark:border-white/10 dark:bg-white/6 dark:text-slate-200">
                      {data.provider_logo && (
                        <img src={data.provider_logo} alt="" className="h-4 w-4 object-contain" />
                      )}
                      <span>{data.provider_name}</span>
                    </div>
                  </div>
                  {data.can_reselect && (
                    <Button
                      variant="ghost"
                      size="sm"
                      onClick={() => reloadOrder("?reselect=1")}
                    >
                      <RefreshCw className="h-3.5 w-3.5" />
                      更换付款方式
                    </Button>
                  )}
                </div>

                {/* Exact Amount Hero Card */}
                <div className="mt-5 rounded-2xl border border-emerald-500/30 bg-emerald-50/55 p-4 sm:p-5 dark:border-emerald-400/25 dark:bg-emerald-500/8">
                  <div className="flex flex-wrap items-center justify-between gap-3">
                    <div>
                      <div className="text-xs font-semibold text-emerald-700 dark:text-emerald-300">
                        应付精确金额（含全部小数）
                      </div>
                      <div className="mt-1.5 flex items-baseline gap-2">
                        <div className="tabular text-3xl font-extrabold tracking-tight text-slate-900 select-all sm:text-4xl dark:text-white">
                          <span>{amtInt}</span>
                          {amtDec && (
                            <span className="text-emerald-600 dark:text-emerald-400">{amtDec}</span>
                          )}
                        </div>
                        <span className="text-base font-bold text-slate-500 dark:text-slate-400">
                          {data.currency}
                        </span>
                      </div>
                    </div>
                    <CopyButton
                      value={data.amount}
                      label="复制应付金额"
                      variant="primary"
                      size="md"
                      onError={() => toast.push("error", "复制失败，请手动选中金额复制")}
                    />
                  </div>
                </div>

                {/* Recipient UID Card */}
                {data.has_payee ? (
                  <div className="mt-3 rounded-2xl border border-slate-200/90 bg-slate-50/70 p-4 sm:p-5 dark:border-white/10 dark:bg-white/4">
                    <div className="flex flex-wrap items-center justify-between gap-3">
                      <div className="min-w-0">
                        <div className="text-xs font-semibold text-slate-500 dark:text-slate-400">
                          收款 UID
                        </div>
                        <div className="mt-1 font-mono text-xl font-bold tracking-wide text-slate-900 break-all select-all sm:text-2xl dark:text-white">
                          {data.uid}
                        </div>
                      </div>
                      <CopyButton
                        value={data.uid}
                        label="复制收款 UID"
                        variant="outline"
                        size="md"
                        onError={() => toast.push("error", "复制失败，请手动选中 UID 复制")}
                      />
                    </div>
                  </div>
                ) : (
                  <div className="mt-4 flex items-start gap-2.5 rounded-xl border border-rose-200 bg-rose-50 px-4 py-3 text-sm text-rose-700 dark:border-rose-500/30 dark:bg-rose-500/10 dark:text-rose-300">
                    <AlertTriangle className="mt-0.5 h-4 w-4 shrink-0" />
                    <span>商户尚未设置收款账户。请联系商户，暂勿转账。</span>
                  </div>
                )}

                {/* Precision warning */}
                {data.has_payee && (
                  <div className="mt-4 flex items-start gap-2.5 rounded-xl border border-amber-200/90 bg-amber-50/80 px-4 py-3 text-xs leading-relaxed text-amber-900 dark:border-amber-400/25 dark:bg-amber-500/10 dark:text-amber-200">
                    <AlertTriangle className="mt-0.5 h-4 w-4 shrink-0 text-amber-600 dark:text-amber-400" />
                    <span>
                      请在交易所内通过<strong>站内转账</strong>向上述 UID 转入完整金额{" "}
                      <strong className="font-mono">
                        {data.amount} {data.currency}
                      </strong>
                      （含全部小数）。金额不符将无法自动匹配。折算比例 1 {data.currency} = 1 USD。
                    </span>
                  </div>
                )}

                {/* Live status radar */}
                <div className="mt-4 flex items-center gap-3 rounded-xl border border-slate-200/80 bg-white px-4 py-3 text-xs text-slate-600 dark:border-white/8 dark:bg-white/3 dark:text-slate-300">
                  <span className="relative flex h-2.5 w-2.5 shrink-0">
                    <span className="absolute inline-flex h-full w-full animate-ping rounded-full bg-emerald-400 opacity-75" />
                    <span className="relative inline-flex h-2.5 w-2.5 rounded-full bg-emerald-500" />
                  </span>
                  <span>{statusBanner}</span>
                </div>
              </div>
            )}

            {/* Footer deadline */}
            <div className="mt-6 flex flex-wrap items-center justify-between gap-2 border-t border-slate-100 pt-4 text-xs text-slate-400 dark:border-white/6 dark:text-slate-500">
              <span>付款截止时间</span>
              <span className="font-mono">{data.expired_at}</span>
            </div>
          </div>
        </Card>
      </main>

      {data.note && (
        <div className="mt-5 rounded-xl border border-slate-200/70 bg-white/70 px-4 py-3 text-xs text-slate-600 dark:border-white/8 dark:bg-white/4 dark:text-slate-300">
          {data.note}
        </div>
      )}
    </div>
  );
}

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

  // Poll while settling
  useEffect(() => {
    if (!data.settlement_pending) return;
    let active = true;
    const id = window.setInterval(async () => {
      try {
        const res = await fetch(`/api/order/status?order_id=${encodeURIComponent(data.trade_no)}`, {
          cache: "no-store",
        });
        const json = await res.json();
        if (active && json?.code === 0 && json.data?.payment_phase !== "settling") {
          const next = await fetchPage(`/pay/${encodeURIComponent(data.trade_no)}`);
          if (next.payload) onBootstrap(next.payload);
        }
      } catch {
        // retry on next tick
      }
    }, 3000);
    return () => {
      active = false;
      window.clearInterval(id);
    };
  }, [data.settlement_pending, data.trade_no, onBootstrap]);

  // Smooth auto-redirect when cleanly paid and return_url is safe
  const cleanPaid =
    !data.cancellation_review &&
    data.status === "PAID" &&
    !data.merchant_review &&
    data.notify_status === "SUCCESS" &&
    isSafeURL(data.return_url);

  useEffect(() => {
    if (!cleanPaid) {
      setRedirectCountdown(null);
      return;
    }
    setRedirectCountdown(3);
    const id = window.setInterval(() => {
      setRedirectCountdown((prev) => {
        if (prev === null || prev <= 1) {
          window.clearInterval(id);
          window.location.href = data.return_url;
          return 0;
        }
        return prev - 1;
      });
    }, 1000);
    return () => window.clearInterval(id);
  }, [cleanPaid, data.return_url]);

  let tone: "ok" | "warn" | "neutral" = "neutral";
  let heading = "订单已关闭";
  let desc = "订单已停止自动核对到账，请勿再转账。如已付款，请联系商户核对。";

  if (data.cancellation_review) {
    if (data.refund_recorded) {
      tone = "ok";
      heading = "退款凭证已登记";
      desc = "请到原付款账户核对入账记录。如未收到，请联系商户，勿再次付款。";
    } else if (data.refund_recheck) {
      tone = "warn";
      heading = "退款凭证需重新核对";
      desc = "请查看原付款账户入账记录，并与商户重新核对退款凭证，勿再次付款。";
    } else {
      tone = "warn";
      heading = "转账待商户核对";
      desc = data.review_amounts?.length
        ? "请联系商户核对订单取消与交付情况，并凭下方到账记录办理退款，勿再次付款。"
        : "请向商户提供转账凭证，核对付款归属、取消记录及退款安排，勿再次付款。";
    }
  } else if (data.status === "PAID") {
    heading = "款项已到账";
    if (data.merchant_review) {
      tone = "warn";
      desc = "转账在付款截止时间后才确认。请联系商户核对订单是否仍可交付，勿重复付款。";
    } else if (data.notify_status !== "SUCCESS") {
      tone = "warn";
      desc = "商城还未确认收到付款通知。请稍后在商城查看订单；若仍显示待付款，请联系商户，勿再次转账。";
    } else {
      tone = "ok";
      desc = "商城已收到付款通知，商品交付进度请以商城订单为准。";
    }
  } else if (data.status === "CANCELED") {
    tone = "neutral";
    heading = "订单已取消";
    desc = "请停止转账。如已付款，请把转账凭证交给商户核对。";
  } else if (data.settlement_pending) {
    tone = "warn";
    heading = "付款已截止，正在核对到账";
    desc = "请勿再转账。付款截止前发起的转账仍在核对，页面会自动更新。";
  }

  return (
    <div className="mx-auto max-w-5xl px-4 pb-12 sm:px-6">
      <BuyerHeader />
      <main className="grid items-start gap-6 lg:grid-cols-[20rem_minmax(0,1fr)]">
        <div className="order-2 lg:order-1">
          <OrderReceipt data={data} />
        </div>
        <Card className="animate-fade-up order-1 overflow-hidden lg:order-2">
          <div
            className={cn(
              "h-1.5 w-full",
              tone === "ok"
                ? "bg-emerald-500"
                : tone === "warn"
                  ? "bg-amber-500"
                  : "bg-slate-400 dark:bg-slate-600"
            )}
          />
          <div className="p-6 sm:p-8">
            <div
              className={cn(
                "inline-flex h-12 w-12 items-center justify-center rounded-2xl",
                tone === "ok"
                  ? "bg-emerald-100 text-emerald-700 dark:bg-emerald-500/15 dark:text-emerald-400"
                  : tone === "warn"
                    ? "bg-amber-100 text-amber-700 dark:bg-amber-500/15 dark:text-amber-400"
                    : "bg-slate-100 text-slate-600 dark:bg-white/8 dark:text-slate-400"
              )}
            >
              {tone === "ok" ? (
                <CheckCircle2 className="h-6 w-6" />
              ) : tone === "warn" ? (
                <Clock className="h-6 w-6" />
              ) : (
                <XCircle className="h-6 w-6" />
              )}
            </div>

            <h1 className="mt-4 text-2xl font-bold tracking-tight text-slate-900 dark:text-white">
              {heading}
            </h1>
            <p className="mt-2 text-sm leading-relaxed text-slate-600 dark:text-slate-300">{desc}</p>

            {data.cancellation_review && data.review_amounts && data.review_amounts.length > 0 && (
              <div className="mt-5 rounded-xl border border-slate-200/80 bg-slate-50/80 p-4 dark:border-white/8 dark:bg-white/4">
                <div className="text-xs font-semibold text-slate-500 dark:text-slate-400">
                  已确认的到账金额
                </div>
                <div className="mt-1.5 space-y-1 font-mono text-2xl font-bold text-slate-900 dark:text-white">
                  {data.review_amounts.map((amt, i) => (
                    <div key={i}>{amt}</div>
                  ))}
                </div>
              </div>
            )}

            {!data.cancellation_review && data.amount && (
              <div className="mt-5 rounded-xl border border-slate-200/80 bg-slate-50/80 p-4 dark:border-white/8 dark:bg-white/4">
                <div className="text-xs font-semibold text-slate-500 dark:text-slate-400">
                  {data.status === "PAID" ? "到账金额" : "原应付金额"}
                </div>
                <div className="mt-1.5 flex items-baseline gap-2">
                  <strong className="font-mono text-2xl font-bold text-slate-900 dark:text-white">
                    {data.amount}
                  </strong>
                  <span className="text-sm font-medium text-slate-500 dark:text-slate-400">
                    {data.currency}
                  </span>
                </div>
              </div>
            )}

            {isSafeURL(data.return_url) && (
              <div className="mt-6 flex flex-wrap items-center gap-3">
                <a
                  href={data.return_url}
                  className="inline-flex h-11 items-center justify-center gap-2 rounded-xl bg-emerald-600 px-5 text-sm font-semibold text-white shadow-sm shadow-emerald-600/20 transition hover:bg-emerald-700 dark:bg-emerald-500 dark:text-slate-950 dark:hover:bg-emerald-400"
                >
                  <span>返回商城</span>
                  <ArrowRight className="h-4 w-4" />
                </a>
                {redirectCountdown !== null && redirectCountdown > 0 && (
                  <span className="text-xs text-slate-500 dark:text-slate-400">
                    {redirectCountdown} 秒后自动跳转…
                  </span>
                )}
              </div>
            )}
          </div>
        </Card>
      </main>
    </div>
  );
}

export function BuyerErrorView({ data }: { data: BuyerErrorData }) {
  return (
    <div className="mx-auto max-w-2xl px-4 pb-12 sm:px-6">
      <BuyerHeader />
      <Card className="animate-fade-up mt-6 overflow-hidden">
        <div
          className={cn(
            "h-1.5 w-full",
            data.can_reselect ? "bg-amber-500" : "bg-rose-500"
          )}
        />
        <div className="p-6 sm:p-8">
          <div
            className={cn(
              "inline-flex h-12 w-12 items-center justify-center rounded-2xl",
              data.can_reselect
                ? "bg-amber-100 text-amber-700 dark:bg-amber-500/15 dark:text-amber-400"
                : "bg-rose-100 text-rose-700 dark:bg-rose-500/15 dark:text-rose-400"
            )}
          >
            <AlertTriangle className="h-6 w-6" />
          </div>
          <h1 className="mt-4 text-xl font-bold text-slate-900 dark:text-white">{data.title}</h1>
          <p className="mt-2 text-sm leading-relaxed text-slate-600 dark:text-slate-300">
            {data.detail}
          </p>
          {data.can_reselect && (
            <div className="mt-6">
              <a
                href="?reselect=1"
                className="inline-flex h-10 items-center justify-center gap-2 rounded-lg bg-emerald-600 px-4 text-sm font-semibold text-white hover:bg-emerald-700 dark:bg-emerald-500 dark:text-slate-950"
              >
                尚未付款，选择其他平台
              </a>
            </div>
          )}
        </div>
      </Card>
    </div>
  );
}
