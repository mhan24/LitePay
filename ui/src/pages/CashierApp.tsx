import React, { useEffect, useMemo, useState } from "react";
import {
  TriangleAlert,
  CircleCheck,
  Clock,
  ExternalLink,
  RotateCw,
  CircleX,
  Wallet,
  Receipt,
  Loader,
  ArrowRight,
  ShieldCheck,
  ChevronDown,
  Coin,
} from "kubai-icons-react/line";
import { fetchPage, isSafeURL, postForm } from "../lib/api";
import { useT } from "../lib/i18n";
import type { BootstrapPayload, BuyerErrorData, CashierData } from "../lib/types";
import { Wordmark, Button, buttonClass, CopyButton, DisplayControls, Notice, toast } from "../components/ui";
const pad = (n: number) => (n < 10 ? "0" + n : String(n));
const defaultProvider = (d: CashierData) =>
  !d.needs_provider
    ? d.provider
    : (d.providers || []).filter((p) => p.enabled).find((p) => p.selected)?.key || (d.providers || []).find((p) => p.enabled)?.key || "";

function CheckoutShell({ data, timer, children }: { data?: CashierData; timer?: React.ReactNode; children: React.ReactNode }) {
  const t = useT();
  return (
    <div className="checkout">
      <header>
        <a href="/">
          <Wordmark />
        </a>
        <DisplayControls />
      </header>
      <main>
        {data && (
          <>
            <div className="bill studio-hero">
              <div className="bill-content">
                <div className="bill-head">
                  <span>
                    <Receipt size={16} strokeWidth={1.85} trigger="none" />
                    {t("orderAmount")}
                  </span>
                  {timer}
                </div>
                <div className="price">
                  <strong>{data.origin_money}</strong>USD
                </div>
                {data.name && <p>{data.name}</p>}
              </div>
            </div>
            <details className="paper">
              <summary>
                <span>{t("orderDetails")}</span>
                <code>{data.out_trade_no}</code>
                <ChevronDown size={17} />
              </summary>
              <dl>
                {[
                  [t("merchantOrderNo"), data.out_trade_no],
                  [t("gatewayTradeNo"), data.trade_no],
                  [t("createdAt"), data.created_at],
                  [t("expiresAt"), data.expired_at],
                  [t("exchangeRate"), "1 USDT / USDC = 1 USD"],
                ].map(
                  ([label, v], i) =>
                    v && (
                      <div key={label}>
                        <dt>{label}</dt>
                        <dd>
                          <span>{v}</span>
                          {i < 2 && <CopyButton variant="ghost" size="xs" value={v} label={t("copy")} copiedLabel={t("copied")} />}
                        </dd>
                      </div>
                    )
                )}
              </dl>
            </details>
            {data.note && <p className="merchant-note">{data.note}</p>}
          </>
        )}
        <div className="pay-body">{children}</div>
      </main>
      <footer>
        <ShieldCheck size={17} />
        {t("footerNote")}
      </footer>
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

const quoteDeadline = (start: number, seconds: number) => (Number.isFinite(seconds) && seconds > 0 ? start + seconds * 1000 : 0);
const secondsLeft = (deadline: number) => Math.max(0, Math.ceil((deadline - Date.now()) / 1000));

export function CashierView({
  initial: data,
  requestedAt,
  onBootstrap,
}: {
  initial: CashierData;
  requestedAt?: number;
  onBootstrap: (payload: BootstrapPayload, requestedAt?: number) => void;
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
  const [sseLive, setSseLive] = useState(false);
  const t = useT();

  // Once the old instruction may be obsolete, keep it hidden until a fresh
  // checkout or result arrives. Never repeat the payment selection POST.
  useEffect(() => {
    if (!refresh) return;
    const controller = new AbortController();
    let timer: number;
    setRefreshFailed(false);
    const url = `/pay/${encodeURIComponent(data.trade_no)}${refresh === "reselect" ? "?reselect=1" : ""}`;
    const started = Date.now();
    fetchPage(url, controller.signal)
      .then((res) => {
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
        if (res.status !== 200 || (payload?.page !== "cashier" && payload?.page !== "result") || payload.data.trade_no !== data.trade_no)
          throw new Error("Unexpected checkout response");
        // A cached zero-second quote would immediately remount and refresh again.
        if (payload.page === "cashier" && quoteDeadline(started, payload.data.remain_seconds) <= Date.now()) throw new Error("Expired quote");
        onBootstrap(payload, started);
      })
      .catch(() => {
        if (controller.signal.aborted) return;
        setRefreshFailed(true);
        timer = window.setTimeout(() => setRetry((n) => n + 1), Math.min(30000, 3000 * 2 ** retry));
      });
    return () => {
      controller.abort();
      window.clearTimeout(timer);
    };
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
    return () => {
      window.clearTimeout(timer);
      document.removeEventListener("visibilitychange", tick);
    };
  }, [refresh, deadline]);

  const isTransferStage = !data.needs_provider && !data.needs_currency;

  // Prefer live SSE updates; fall back seamlessly to the existing polling loop.
  useEffect(() => {
    if (submitting || refresh || typeof EventSource === "undefined") {
      setSseLive(false);
      return;
    }
    const es = new EventSource(`/api/order/events?order_id=${encodeURIComponent(data.trade_no)}`);
    const onOpen = () => setSseLive(true);
    const onError = () => setSseLive(false);
    const onStatus = (ev: MessageEvent) => {
      setSseLive(true);
      try {
        const d = JSON.parse(ev.data);
        const accepting = d.accepting_payment === true && d.payment_phase === "accepting_payment";
        const sameStage = isTransferStage
          ? accepting && d.status === "READY" && d.provider === data.provider && d.currency === data.currency && d.amount === data.amount
          : d.status === data.status && accepting;
        const changed =
          Number.isInteger(data.selection_changes) && Number.isInteger(d.selection_changes) && d.selection_changes !== data.selection_changes;
        if (d.trade_no !== data.trade_no || changed || !sameStage || (d.cancellation_review_status && d.cancellation_review_status !== "none")) {
          es.close();
          setRefresh("status");
        }
      } catch {
        /* ignore malformed event */
      }
    };
    es.addEventListener("open", onOpen);
    es.addEventListener("error", onError);
    es.addEventListener("status", onStatus as EventListener);
    return () => {
      es.close();
      setSseLive(false);
    };
  }, [isTransferStage, data.trade_no, data.status, data.provider, data.currency, data.amount, data.selection_changes, refresh, submitting]);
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
    let disposed = false,
      runs = 0,
      failures = 0,
      retryUntil = 0,
      timer: number | null = null,
      activeController: AbortController | null = null;
    const schedule = (ms: number) => {
      if (disposed) return;
      if (timer !== null) window.clearTimeout(timer);
      timer = window.setTimeout(poll, ms);
    };
    const poll = async () => {
      if (disposed || activeController) return;
      const wait = retryUntil - Date.now();
      if (wait > 0) {
        schedule(wait);
        return;
      }
      const controller = new AbortController();
      activeController = controller;
      const timeoutId = window.setTimeout(() => controller.abort(), 8000);
      const started = Date.now();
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
        const changed =
          Number.isInteger(data.selection_changes) && Number.isInteger(d.selection_changes) && d.selection_changes !== data.selection_changes;
        if (
          d.trade_no !== data.trade_no ||
          changed ||
          !sameStage ||
          updatedDeadline <= Date.now() ||
          (d.cancellation_review_status && d.cancellation_review_status !== "none")
        ) {
          setRefresh("status");
          return;
        }
        failures = 0;
        retryUntil = 0;
        runs++;
        setDeadline((previous) => Math.min(previous, updatedDeadline));
        setStatusUnavailable(false);
      } catch {
        if (!disposed) {
          setStatusUnavailable(true);
          failures = Math.min(failures + 1, 5);
          if (retryAfter > 0) retryUntil = Math.max(retryUntil, Date.now() + retryAfter);
        }
      } finally {
        window.clearTimeout(timeoutId);
        activeController = null;
      }
      if (!disposed) {
        let delay = !isTransferStage ? 10000 : runs < 30 ? 3000 : runs < 120 ? 5000 : 10000;
        if (failures > 0) delay = Math.min(30000, delay * Math.pow(2, failures - 1));
        if (document.hidden) delay = Math.max(delay, 10000);
        schedule(delay);
      }
    };
    const onVis = () => {
      if (!document.hidden && !activeController) schedule(150);
    };
    document.addEventListener("visibilitychange", onVis);
    schedule(isTransferStage ? 1800 : formError ? 500 : 10000);
    return () => {
      disposed = true;
      if (timer !== null) window.clearTimeout(timer);
      activeController?.abort();
      document.removeEventListener("visibilitychange", onVis);
    };
  }, [
    isTransferStage,
    data.trade_no,
    data.status,
    data.provider,
    data.currency,
    data.amount,
    data.selection_changes,
    refresh,
    submitting,
    formError,
  ]);

  const activeProviderObj = useMemo(() => (data.providers || []).find((p) => p.key === selectedProvider), [data.providers, selectedProvider]);

  const providerName = activeProviderObj?.name || data.provider_name;
  const handleSelectPayment = async (providerKey: string, currency: string) => {
    if (submitting || refresh || Date.now() >= deadline) return;
    setSubmitting(true);
    setFormError(null);
    try {
      const res = await postForm("/api/order/payment", {
        trade_no: data.trade_no,
        provider: providerKey,
        currency,
        selection_changes: data.selection_changes?.toString(),
      });
      if (res.data.ok) {
        setRefresh("status");
        return;
      }
      const msg = res.data.message || "暂时无法生成付款信息，请稍后重试或改选其他交易所";
      toast.error(msg);
      if (res.status === 409 || res.status >= 500) {
        setRefresh("status");
        return;
      }
      setFormError(msg);
    } catch {
      setRefresh("status");
    } finally {
      setSubmitting(false);
    }
  };

  if (refresh || statusUnavailable)
    return (
      <CheckoutShell data={data}>
        <section className="outcome" data-tone={refreshFailed ? "warning" : "info"}>
          <span className="outcome-icon" aria-hidden="true">
            {refreshFailed ? <TriangleAlert strokeWidth={1.85} trigger="none" /> : <Loader strokeWidth={1.85} trigger="none" className="animate-spin" />}
          </span>
          <h1>{refreshFailed ? "暂时无法查询订单" : !refresh ? "暂时无法确认收款状态" : "正在更新订单状态"}</h1>
          <p className="my-3 text-sm text-muted-foreground">请先暂停转账，等待订单状态更新。如已转账，请勿重复付款。</p>
          {!refresh && <p className="text-sm text-muted-foreground">页面会自动重试查询。</p>}
          {refreshFailed && <Button onClick={() => setRetry((n) => n + 1)}>重新查询</Button>}
        </section>
      </CheckoutShell>
    );

  const currencyTitle = providerName ? t("chooseProviderCurrency", { provider: providerName }) : t("chooseCurrency");
  const choices = activeProviderObj?.currencies || data.currency_options || [];
  const change = data.can_reselect && (isTransferStage || data.needs_currency) && (
    <Button variant="outline" size="sm" disabled={submitting} onClick={() => setRefresh("reselect")}>
      <RotateCw trigger="auto" />
      {t("changeMethod")}
    </Button>
  );
  return (
    <CheckoutShell
      data={data}
      timer={
        <span className="deadline" data-urgent={remain <= 120}>
          <Clock size={17} trigger="none" />
          {t("remaining")} {pad(Math.floor(remain / 60))}:{pad(remain % 60)}
        </span>
      }
    >
      {formError && <Notice tone="danger">{formError}</Notice>}
      {!isTransferStage ? (
        <>
          <div className="pay-heading">
            <h1>{data.needs_currency ? currencyTitle : t("chooseProvider")}</h1>
            {change}
          </div>
          {data.needs_provider && (
            <div className="providers">
              {data.providers?.map((p) => (
                <div key={p.key}>
                  <button
                    type="button"
                    className="provider"
                    aria-pressed={selectedProvider === p.key}
                    disabled={!p.enabled || submitting}
                    onClick={() => setSelectedProvider(p.key)}
                  >
                    {p.logo ? <img width="32" height="32" src={p.logo} alt="" /> : <Wallet size={28} />}
                    <span>
                      <strong>{p.name}</strong>
                      <small>{p.enabled ? p.currencies.map((c) => c.currency).join(" · ") : t("unavailable")}</small>
                      {p.enabled && p.has_success_rate && p.success_label && <small>{p.success_label}</small>}
                    </span>
                    <i />
                  </button>
                  {p.enabled && p.register_url && isSafeURL(p.register_url) && (
                    <a href={p.register_url} target="_blank" rel="noopener noreferrer">
                      {t("registerAt", { provider: p.name })}
                      <ExternalLink size={14} />
                    </a>
                  )}
                </div>
              ))}
            </div>
          )}
          {!data.needs_currency && providerName && <h2 className="coin-title">{currencyTitle}</h2>}
          <div className="coins">
            {choices.map((cur) => (
              <Button
                key={cur.currency}
                variant="outline"
                size="lg"
                loading={submitting}
                disabled={!cur.enabled || submitting}
                onClick={() => handleSelectPayment(activeProviderObj?.key || data.provider, cur.currency)}
              >
                {cur.icon ? <img width="28" height="28" src={cur.icon} alt="" /> : <Coin />}
                <b>{cur.currency}</b>
                <span>{cur.enabled ? t("payNow") : t("unavailable")}</span>
                <ArrowRight trigger="auto" />
              </Button>
            ))}
            {!choices.length && <p>{t("noCurrencies")}</p>}
          </div>
        </>
      ) : (
        <>
          <div className="pay-heading">
            <h1 aria-label={`${data.provider_name} · 核对并完成站内转账`}>
              {data.provider_logo && <img width="28" height="28" alt="" src={data.provider_logo} />}
              {t("internalTransfer", { provider: data.provider_name })}
            </h1>
            {change}
          </div>
          <div className="transfer">
            <div>
              <div>
                <small>{t("amountDueHint")}</small>
                <strong>
                  {data.amount} <em>{data.currency}</em>
                </strong>
              </div>
              <CopyButton value={data.amount} label={t("copyAmount")} copiedLabel={t("copied")} variant="default" />
            </div>
            {data.has_payee && (
              <div>
                <div>
                  <small>{t("payeeUid")}</small>
                  <strong>{data.uid}</strong>
                </div>
                <CopyButton value={data.uid} label={t("copyUid")} copiedLabel={t("copied")} />
              </div>
            )}
          </div>
          <Notice>
            {t("transferNotice", { provider: data.provider_name, amount: data.amount, currency: data.currency })}
          </Notice>
          <p className="waiting" role="status">
            <i />
            {sseLive ? t("waitingLive") : t("waitingPoll")}
          </p>
        </>
      )}
    </CheckoutShell>
  );
}

function resolveResultMeta(d: CashierData) {
  if (d.cancellation_review) {
    if (d.refund_recheck)
      return {
        heading: "退款凭证需重新核对",
        subtitle: "这笔订单的退款记录需要重新核对。请联系商户确认退款进度。",
        tone: "warning" as const,
        Icon: TriangleAlert,
      };
    if (d.refund_recorded)
      return {
        heading: "退款凭证已登记",
        subtitle: "商户已登记原路退款凭证。请登录付款时使用的交易所账户，核对退款是否到账。",
        tone: "success" as const,
        Icon: CircleCheck,
      };
    return {
      heading: "转账待商户核对",
      subtitle: "订单关闭后查到了您的转账。请联系商户核对这笔款项和退款安排。",
      tone: "warning" as const,
      Icon: TriangleAlert,
    };
  }
  if (d.settlement_pending)
    return { heading: "正在核对到账", subtitle: "付款时间已结束，请勿继续转账。稍后可重新打开此页查看结果。", tone: "info" as const, Icon: Clock };
  if (d.status === "PAID") {
    if (d.merchant_review || d.notify_status === "EXHAUSTED")
      return {
        heading: "款项已到账 · 待商户确认",
        subtitle: "请联系商户核对订单和交付进度，请勿重复付款。",
        tone: "warning" as const,
        Icon: TriangleAlert,
      };
    if (d.notify_status !== "SUCCESS")
      return { heading: "款项已到账", subtitle: "商城尚未确认收到付款通知，请勿重复付款。", tone: "info" as const, Icon: Clock };
    return { heading: "款项已到账", subtitle: "商城已收到付款通知。请返回商城查看订单进度。", tone: "success" as const, Icon: CircleCheck };
  }
  if (d.status === "CANCELED")
    return { heading: "订单已取消", subtitle: "订单已关闭，请勿再向收款账号转账。", tone: "destructive" as const, Icon: CircleX };
  return {
    heading: "订单已过期",
    subtitle: "付款时间已过，请勿再转账。如已付款，请保留凭证并联系商户核对。尚未付款可返回商城重新下单。",
    tone: "secondary" as const,
    Icon: Clock,
  };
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
      } catch {
        /* Keep the last known result while offline. */
      }
      if (!controller.signal.aborted) timer = window.setTimeout(poll, document.hidden ? 30000 : 4000);
    };
    timer = window.setTimeout(poll, 4000);
    return () => {
      controller.abort();
      window.clearTimeout(timer);
    };
  }, [data.settlement_pending, awaitingAck, data.trade_no, onBootstrap]);

  useEffect(() => {
    if (!redirect) return;
    let seconds = 3;
    setRedirectCountdown(3);
    const id = window.setInterval(() => {
      setRedirectCountdown(--seconds);
      if (seconds === 0) {
        window.clearInterval(id);
        window.location.href = data.return_url;
      }
    }, 1000);
    return () => window.clearInterval(id);
  }, [redirect, data.return_url]);

  const { heading, subtitle, tone, Icon } = resolveResultMeta(data);

  return (
    <CheckoutShell data={data}>
      <section className="outcome" data-tone={tone}>
        <span className="outcome-icon" aria-hidden="true">
          <Icon strokeWidth={1.85} trigger="none" />
        </span>
        <h1>{heading}</h1>
        <p>{subtitle}</p>
        {((paid && data.amount) || !!data.review_amounts?.length) && (
          <div className="settled">
            {data.cancellation_review ? "核对到账金额" : "到账金额"}
            {data.review_amounts?.length ? (
              data.review_amounts.map((amt, i) => <strong key={i}>{amt}</strong>)
            ) : (
              <strong>
                {data.amount} {data.currency}
              </strong>
            )}
          </div>
        )}
        {isSafeURL(data.return_url) && (
          <>
            <a href={data.return_url} className={buttonClass("default", "lg")}>
              返回商城
              <ArrowRight />
            </a>
            {redirect && redirectCountdown !== null && redirectCountdown > 0 && <small>{redirectCountdown} 秒后自动跳转…</small>}
          </>
        )}
      </section>
    </CheckoutShell>
  );
}

export function BuyerErrorView({ data }: { data: BuyerErrorData }) {
  return (
    <CheckoutShell>
      <section className="outcome" data-tone="warning">
        <span className="outcome-icon" aria-hidden="true">
          <TriangleAlert strokeWidth={1.85} trigger="none" />
        </span>
        <h1>{data.title || "暂时无法收款"}</h1>
        <p>{data.detail}</p>
        {data.can_reselect && data.trade_no && (
          <a href={`/pay/${encodeURIComponent(data.trade_no)}?reselect=1`} className={buttonClass()}>
            选择其他付款方式
            <ArrowRight />
          </a>
        )}
        {data.retryable && !data.can_reselect && (
          <Button onClick={() => window.location.reload()}>
            <RotateCw />
            重新查询
          </Button>
        )}
      </section>
    </CheckoutShell>
  );
}
