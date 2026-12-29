import React, { useState } from "react";
import { BellRing, CircleCheck, Clock, FileSearch, History, RotateCw, RotateCcw, ShieldAlert, Wrench, CircleX, ArrowLeft, ChevronDown, ChevronUp } from "kubai-icons-react/line";
import { runFormAction } from "../lib/api";
import { useT } from "../lib/i18n";
import type { OrderDetailData } from "../lib/types";
import {
  Badge,
  Button,
  Card,
  CardContent,
  CardDescription,
  CardHeader,
  CardTitle,
  ConfirmDialog,
  CopyBox,
  Field,
  Input,
  Notice,
  OrderStatusBadge,
  Select,
} from "../components/ui";

function ActionCard({
  icon,
  title,
  desc,
  className,
  titleClass,
  children,
}: {
  icon: React.ReactNode;
  title: string;
  desc?: string;
  className?: string;
  titleClass?: string;
  children: React.ReactNode;
}) {
  return (
    <Card className={className}>
      <CardHeader>
        <div className="flex items-center gap-2">
          {icon}
          <CardTitle className={titleClass}>{title}</CardTitle>
        </div>
        {desc && <CardDescription>{desc}</CardDescription>}
      </CardHeader>
      <CardContent className="space-y-2.5">{children}</CardContent>
    </Card>
  );
}

const disputeLabels = { excluded: "已确认无额外到账", refunded: "已核实外部退款" };

function DisputeForm({
  tx,
  disabled,
  onSubmit,
}: {
  tx: OrderDetailData["pending_disputes"][number];
  disabled: boolean;
  onSubmit: (outcome: keyof typeof disputeLabels, reference: string, reason: string) => void;
}) {
  const [outcome, setOutcome] = useState("");
  const [reference, setReference] = useState("");
  const [reason, setReason] = useState("");
  const recordedRefund = tx.state === "confirmed";
  return (
    <div className="space-y-2 entry">
      <div className="font-semibold wrap-anywhere">
        {tx.provider_label} · 事件 {tx.event_id}
      </div>
      <p>
        {tx.reason_label} · {tx.occurred_at}
      </p>
      <Select aria-label="冲突核对结论" value={outcome} onChange={(e) => setOutcome(e.target.value)} className="text-xs">
        <option value="">请选择平台核对结论</option>
        {!recordedRefund && <option value="excluded">{disputeLabels.excluded}</option>}
        <option value="refunded">{disputeLabels.refunded}</option>
      </Select>
      <Input
        placeholder={recordedRefund ? "原外部退款凭证（最多 200 字）" : "平台工单号或外部退款凭证（最多 200 字）"}
        value={reference}
        onChange={(e) => setReference(e.target.value)}
      />
      <Input placeholder="冲突核对说明（必填，最多 300 字）" value={reason} onChange={(e) => setReason(e.target.value)} />
      <Button
        size="sm"
        className="w-full"
        disabled={disabled || !outcome || !reference.trim() || !reason.trim()}
        onClick={() => {
          if (outcome === "excluded" || outcome === "refunded") onSubmit(outcome, reference.trim(), reason.trim());
        }}
      >
        记录核对结论
      </Button>
    </div>
  );
}

export function AdminOrderDetail({
  data,
  adminPath,
  onNavigate,
  onRefresh,
}: {
  data: OrderDetailData;
  adminPath: string;
  onNavigate: (url: string) => void;
  onRefresh: () => Promise<void>;
}) {
  const t = useT();
  const { order } = data;
  const baseURL = `${adminPath}/orders/${encodeURIComponent(order.trade_no)}`;
  const [busyAction, setBusyAction] = useState<string | null>(null);
  const [confirmState, setConfirmState] = useState<{
    title: string;
    description: string;
    confirmLabel: string;
    danger?: boolean;
    run: () => Promise<void>;
  } | null>(null);
  const [retryReason, setRetryReason] = useState("");
  const [rescanReason, setRescanReason] = useState("");
  const [rec, setRec] = useState({ provider: order.provider || data.providers[0]?.key || "binance", eventId: "", reason: "" });
  const [refundInputs, setRefundInputs] = useState<Record<string, { reference: string; reason: string }>>({});
  const [expandedTx, setExpandedTx] = useState<Record<string, boolean>>({});

  const runPost = async (key: string, endpoint: string, fields: Record<string, string | undefined>) => {
    if (busyAction) return;
    setBusyAction(key);
    const ok = await runFormAction(endpoint, { csrf: data.base.csrf, ...fields }, { okMsg: "操作成功", errMsg: "操作失败，请核对信息后重试" });
    setConfirmState(null);
    if (ok) {
      // Keep edits made during the request, including drafts for other actions.
      if (key === "rescan") setRescanReason((current) => (current === rescanReason ? "" : current));
      if (key === "retry") setRetryReason((current) => (current === retryReason ? "" : current));
      await onRefresh();
    }
    setBusyAction(null);
  };

  const canRetry =
    order.status === "PAID" &&
    data.cancellation_reviews.length === 0 &&
    data.callbacks.some((cb) => !cb.delivered && (cb.state === "merchant_review" || cb.state === "exhausted"));
  const hasAudit =
    data.historical_scans.length +
      data.payment_recoveries.length +
      data.recoveries.length +
      data.cancellation_review_audits.length +
      data.dispute_audits.length >
    0;

  return (
    <div className="workspace detail">
      <div className="crumbs">
        <Button variant="ghost" size="xs" onClick={() => onNavigate(adminPath + "/orders")}>
          <ArrowLeft />
          {t("backToOrders")}
        </Button>
        <Button variant="outline" size="sm" disabled={busyAction !== null} onClick={onRefresh}>
          <RotateCw />
          {t("refreshStatus")}
        </Button>
      </div>
      <header className="detail-heading">
        <h1>{t("orderDetailTitle")}</h1>
        <OrderStatusBadge status={order.status} />
      </header>

      {data.uncovered_cancellation_receipts > 0 && (
        <Notice>
          有 <strong>{data.uncovered_cancellation_receipts}</strong> 笔关联流水尚未纳入退款登记。请先核对原始流水和订单归属，避免重复退款。
        </Notice>
      )}

      {data.shared_receipts?.length > 0 && (
        <Notice>
          下列流水同时匹配多笔订单，尚未确定归属。请一并核对所有候选订单。同一流水共用一份核对结论，切勿重复退款。
          {data.shared_receipts.map((r) => (
            <div className="mt-1 wrap-anywhere" key={JSON.stringify([r.provider, r.event_id, r.trade_no])}>
              {r.provider_label} · 事件 {r.event_id} · {r.amount} {r.currency} · 其他候选订单{" "}
              <a className="font-semibold underline" href={`${adminPath}/orders/${encodeURIComponent(r.trade_no)}`}>
                {r.trade_no}
              </a>
            </div>
          ))}
        </Notice>
      )}

      <section className="order-sheet">
        <div className="sheet-amount">
          <div className="text-xs font-semibold tracking-wider text-primary uppercase">{t("payAmountOriginal")}</div>
          <div className="mt-2 flex items-baseline gap-2">
            {order.has_pay ? (
              <>
                <span className="font-mono-num text-2xl font-bold text-foreground">{order.pay_amount}</span>
                <span className="text-xs font-semibold text-primary">{order.currency}</span>
              </>
            ) : (
              <span className="text-lg font-semibold text-muted-foreground">{t("notSelectedYet")}</span>
            )}
          </div>
          <div className="mt-1.5 font-mono-num text-xs text-muted-foreground">{t("merchantOriginalPrice", { amount: order.original })}</div>
        </div>

        <div className="sheet-facts">
          <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
            <CopyBox label={t("merchantOrderNoCode")} value={order.out_trade_no} />
            <CopyBox label={t("gatewayTradeNoCode")} value={order.trade_no} />
          </div>
          <div className="grid grid-cols-2 gap-3 pt-1 text-xs sm:grid-cols-4">
            {[
              [t("itemName"), order.name || "—", "wrap-anywhere font-medium text-foreground"],
              [
                t("channelAndUid"),
                `${order.provider_label || t("notSelected")}${order.receiver ? ` · ${order.receiver}` : ""}`,
                "font-medium text-foreground",
              ],
              [t("createdAt"), order.created_at, "font-mono-num text-muted-foreground"],
              [order.paid_at ? t("paidAt") : t("expireAt"), order.paid_at || order.expires_at, "font-mono-num text-muted-foreground"],
            ].map(([k, v, cls]) => (
              <div key={k}>
                <div className="text-xs text-muted-foreground">{k}</div>
                <div className={`mt-0.5 ${cls}`}>{v}</div>
              </div>
            ))}
          </div>
        </div>
      </section>
      <div className="casework">
        <div className="history-list panel">
          <Card>
            <CardHeader>
              <CardTitle>{t("paymentAttemptsTitle")}</CardTitle>
              <Badge variant="secondary">{data.payment_attempts.length} 条</Badge>
            </CardHeader>
            <CardContent>
              {data.payment_attempts.length === 0 ? (
                <p className="text-xs text-muted-foreground">{t("paymentAttemptsEmpty")}</p>
              ) : (
                <div className="space-y-2.5">
                  {data.payment_attempts.map((a, i) => (
                    <div key={i} className="event-row">
                      <div>
                        <span className="font-semibold text-foreground">{a.provider_label}</span>
                        <span className="mx-1.5 text-muted-foreground">·</span>
                        <span className="font-mono-num font-semibold text-primary">
                          {a.amount} {a.currency}
                        </span>
                        <div className="mt-0.5 font-mono-num text-xs text-muted-foreground">收款号：{a.receiver}</div>
                      </div>
                      <div className="text-right font-mono-num text-xs text-muted-foreground">
                        <div>选定：{a.selected_at}</div>
                        <div>到期：{a.expires_at}</div>
                      </div>
                    </div>
                  ))}
                </div>
              )}
            </CardContent>
          </Card>

          <Card>
            <CardHeader>
              <CardTitle>{t("linkedTxTitle")}</CardTitle>
              <Badge variant={data.transactions.length > 0 ? "success" : "secondary"}>{data.transactions.length} 笔</Badge>
            </CardHeader>
            <CardContent>
              {data.transactions.length === 0 ? (
                <p className="text-xs text-muted-foreground">{t("linkedTxEmpty")}</p>
              ) : (
                <div className="space-y-3">
                  {data.transactions.map((tx) => {
                    const key = `${tx.provider}-${tx.event_id}`,
                      open = !!expandedTx[key];
                    const settlement = tx.claimed && (tx.reason === "claimed" || tx.reason === "manual_reconciled");
                    return (
                      <div key={key} className="entry">
                        <div className="flex flex-wrap items-start justify-between gap-2">
                          <div className="min-w-0">
                            <div className="flex flex-wrap items-center gap-2">
                              <span className="font-semibold text-foreground">{tx.provider_label}</span>
                              <Badge variant={tx.state === "confirmed" ? "success" : "warning"}>{tx.state_label}</Badge>
                              {tx.claimed && <Badge variant="info">{settlement ? tx.reason_label : "已核销绑定"}</Badge>}
                            </div>
                            <div className="mt-1 font-mono-num text-xs text-muted-foreground wrap-anywhere">事件：{tx.event_id}</div>
                            {tx.reference && (
                              <div className="mt-0.5 font-mono-num text-xs text-muted-foreground wrap-anywhere">参考号：{tx.reference}</div>
                            )}
                          </div>
                          <div className="text-right">
                            <div className="font-mono-num text-sm font-bold text-foreground">
                              {tx.amount_uncertain ? "金额待核对" : `${tx.amount} ${tx.currency}`}
                            </div>
                            <div className="mt-0.5 font-mono-num text-xs text-muted-foreground">{tx.occurred_at}</div>
                          </div>
                        </div>
                        {!settlement && tx.reason_label && (
                          <div className="mt-2 rounded-lg bg-caution px-2.5 py-1.5 text-xs text-warning">说明：{tx.reason_label}</div>
                        )}
                        {(tx.raw_amount || tx.assets) && (
                          <div className="mt-2">
                            <button
                              type="button"
                              onClick={() => setExpandedTx((p) => ({ ...p, [key]: !p[key] }))}
                              className="inline-flex items-center gap-1 text-xs font-medium text-muted-foreground hover:text-foreground cursor-pointer"
                            >
                              {open ? <ChevronUp className="h-3.5 w-3.5" /> : <ChevronDown className="h-3.5 w-3.5" />}
                              <span>{open ? "收起原始字段" : "展开原始金额/资产明细"}</span>
                            </button>
                            {open && (
                              <pre className="mt-2 overflow-x-auto rounded-lg bg-slate-950 p-3 font-mono text-xs text-slate-100">
                                {tx.raw_amount ? `raw_amount: ${tx.raw_amount}\n` : ""}
                                {tx.assets ? `assets: ${tx.assets}` : ""}
                              </pre>
                            )}
                          </div>
                        )}
                      </div>
                    );
                  })}
                </div>
              )}
            </CardContent>
          </Card>

          <Card>
            <CardHeader>
              <CardTitle>{t("callbacksTitle")}</CardTitle>
              <Badge variant="secondary">{data.logs.length} 条记录</Badge>
            </CardHeader>
            <CardContent>
              {data.callbacks.length > 0 && (
                <div className="space-y-2">
                  {data.callbacks.map((cb, idx) => (
                    <div key={idx} className="event-row">
                      <div className="flex items-center gap-2">
                        <Badge variant={cb.delivered ? "success" : cb.state === "exhausted" ? "destructive" : "warning"}>
                          {cb.delivered ? "已确认送达" : cb.state_label}
                        </Badge>
                        <span className="font-mono-num text-muted-foreground">已尝试 {cb.attempts} 次</span>
                      </div>
                      <div className="font-mono-num text-xs text-muted-foreground">
                        {cb.delivered
                          ? `送达：${cb.delivered_at}`
                          : (cb.state === "queued" || !cb.state) && cb.next_at
                            ? `下次投递：${cb.next_at}`
                            : null}
                      </div>
                      {cb.last_error_label && !cb.delivered && (
                        <div className="w-full text-xs text-destructive">最近失败：{cb.last_error_label}</div>
                      )}
                    </div>
                  ))}
                </div>
              )}
              {data.logs.length > 0 ? (
                <div className="mt-3.5 space-y-1.5 border-t border-border pt-3.5">
                  {data.logs.map((l, idx) => (
                    <div key={idx} className="flex items-start justify-between gap-3 rounded-lg px-2 py-1.5 text-xs hover:bg-muted/40">
                      <div className="flex min-w-0 items-start gap-2">
                        {l.success ? (
                          <CircleCheck className="mt-0.5 h-3.5 w-3.5 shrink-0 text-good" />
                        ) : l.error === "callback_interrupted" ? (
                          <Clock className="mt-0.5 h-3.5 w-3.5 shrink-0 text-muted-foreground" />
                        ) : (
                          <CircleX className="mt-0.5 h-3.5 w-3.5 shrink-0 text-destructive" />
                        )}
                        <div className="min-w-0">
                          <span className="font-medium text-foreground">
                            {l.error === "callback_interrupted" ? "投递中断" : `第 ${l.attempt} 次投递`} · HTTP {l.status_code || "—"}
                          </span>
                          {l.error_label && <div className="mt-0.5 text-xs text-destructive break-words">{l.error_label}</div>}
                        </div>
                      </div>
                      <span className="shrink-0 font-mono-num text-xs text-muted-foreground">{l.created_at}</span>
                    </div>
                  ))}
                </div>
              ) : (
                data.callbacks.length === 0 && <p className="text-xs text-muted-foreground">{t("callbacksEmpty")}</p>
              )}
            </CardContent>
          </Card>

          {hasAudit && (
            <Card>
              <CardHeader>
                <CardTitle>{t("opsAuditTitle")}</CardTitle>
              </CardHeader>
              <CardContent className="space-y-4 text-xs">
                {data.historical_scans.length > 0 && (
                  <div className="space-y-1.5">
                    <div className="text-xs font-semibold text-muted-foreground uppercase">历史补查任务</div>
                    {data.historical_scans.map((hs, i) => (
                      <div key={i} className="flex flex-wrap items-center justify-between gap-2 entry">
                        <div className="flex items-center gap-2">
                          <Badge variant={hs.state === "completed" ? "success" : "info"}>{hs.state_label}</Badge>
                          <span className="font-medium">{hs.provider_label}</span>
                          <span className="text-muted-foreground">{hs.automatic ? "自动触发" : `操作人：${hs.operator}`}</span>
                        </div>
                        <span className="font-mono-num text-xs text-muted-foreground">水位 {hs.cursor}</span>
                        {hs.last_error && <div className="w-full text-xs text-destructive">{hs.last_error}</div>}
                      </div>
                    ))}
                  </div>
                )}
                {data.payment_recoveries.length > 0 && (
                  <div className="space-y-1.5">
                    <div className="text-xs font-semibold text-muted-foreground uppercase">人工补单记录</div>
                    {data.payment_recoveries.map((pr, i) => (
                      <div key={i} className="entry">
                        <div className="flex items-center justify-between">
                          <span className="font-medium">
                            {pr.provider_label} · {pr.event_id}
                          </span>
                          <span className="font-mono-num text-xs text-muted-foreground">{pr.created_at}</span>
                        </div>
                        <div className="mt-0.5 text-xs text-muted-foreground">
                          操作人：{pr.operator}
                          {pr.reason ? ` · 备注：${pr.reason}` : ""}
                        </div>
                      </div>
                    ))}
                  </div>
                )}
                {data.recoveries.length > 0 && (
                  <div className="space-y-1.5">
                    <div className="text-xs font-semibold text-muted-foreground uppercase">手动重发回调记录</div>
                    {data.recoveries.map((r, i) => (
                      <div key={i} className="flex items-center justify-between entry">
                        <span>
                          {r.operator} 重置通知（原尝试 {r.previous_attempts} 次）{r.reason ? ` · ${r.reason}` : ""}
                        </span>
                        <span className="font-mono-num text-xs text-muted-foreground">{r.created_at}</span>
                      </div>
                    ))}
                  </div>
                )}
                {data.dispute_audits.length > 0 && (
                  <div className="space-y-1.5">
                    <div className="text-xs font-semibold text-muted-foreground">冲突流水核对记录</div>
                    {data.dispute_audits.map((d, i) => (
                      <div key={i} className="space-y-1 entry wrap-anywhere">
                        <div>
                          {d.provider_label} · {d.event_id} · {disputeLabels[d.outcome]}
                          {!d.current && "（恢复前记录）"}
                        </div>
                        <div>
                          凭证：{d.reference} · {d.reason}
                        </div>
                        <div className="text-xs text-muted-foreground">
                          {d.operator} · {d.created_at}
                        </div>
                      </div>
                    ))}
                  </div>
                )}
                {data.cancellation_review_audits.length > 0 && (
                  <div className="space-y-1.5">
                    <div className="text-xs font-semibold text-muted-foreground uppercase">退款凭证登记记录</div>
                    {data.cancellation_review_audits.map((ra, i) => (
                      <div key={i} className="space-y-1 entry wrap-anywhere">
                        <div>
                          {ra.provider_label} · {ra.event_id}
                          {!ra.current_generation && "（恢复前记录）"}
                        </div>
                        <div className="font-mono-num font-semibold text-good">凭证：{ra.refund_reference}</div>
                        <div>{ra.reason}</div>
                        <div className="text-xs text-muted-foreground">
                          {ra.operator} · {ra.created_at}
                        </div>
                      </div>
                    ))}
                  </div>
                )}
              </CardContent>
            </Card>
          )}
        </div>

        <div className="actions">
          {data.pending_disputes.length > 0 && (
            <ActionCard
              icon={<ShieldAlert className="h-4 w-4 text-warning" />}
              title={t("actionDisputeTitle")}
              desc="请先在交易所核实流水，无法确认时保留待核对状态。恢复备份后请核对原凭证，切勿重复转账。"
            >
              {data.pending_disputes.map((tx) => (
                <DisputeForm
                  key={`${tx.provider}-${tx.event_id}-${tx.state}`}
                  tx={tx}
                  disabled={busyAction !== null}
                  onSubmit={(outcome, reference, reason) =>
                    setConfirmState({
                      title: "确认记录冲突流水核对结论？",
                      description: `${tx.provider_label} 事件 ${tx.event_id}，${disputeLabels[outcome]}，凭证「${reference}」。${data.shared_receipts?.some((r) => r.provider === tx.provider && r.event_id === tx.event_id) ? "此结论适用于这笔流水的所有候选订单。" : ""}此操作会关闭该项核对，不会发起退款、核销订单或发送付款通知。`,
                      confirmLabel: "确认记录",
                      run: () =>
                        runPost("dispute", `${baseURL}/dispute-review`, {
                          provider: tx.provider,
                          event_id: tx.event_id,
                          generation: data.review_generation,
                          outcome,
                          reference,
                          reason,
                        }),
                    })
                  }
                />
              ))}
            </ActionCard>
          )}
          {data.cancellation_reviews.length > 0 && (
            <ActionCard icon={<ShieldAlert className="h-4 w-4 text-warning" />} title={t("actionRefundTitle")} className="border-warning/40">
              {data.cancellation_reviews.map((rv) => {
                const key = `${rv.provider}-${rv.event_id}`,
                  form = refundInputs[key] || { reference: "", reason: "" },
                  resolved = rv.current,
                  needsDispute = data.pending_disputes.some((tx) => tx.provider === rv.provider && tx.event_id === rv.event_id);
                return (
                  <div key={rv.id} className="entry">
                    <div className="flex items-center justify-between gap-2">
                      <span className="font-semibold text-foreground">
                        {rv.provider_label} · {rv.amount} {rv.currency}
                      </span>
                      <Badge variant={resolved ? "success" : "warning"}>
                        {resolved ? "已登记退款" : rv.state === "refund_recorded" ? "需重新核对" : rv.evidence_state_label}
                      </Badge>
                    </div>
                    <div className="mt-1 font-mono-num text-xs text-muted-foreground wrap-anywhere">事件：{rv.event_id}</div>
                    {rv.refund_reference && (
                      <div className="mt-2 rounded-lg bg-positive px-2.5 py-1.5 text-xs text-good">
                        退款凭证：{rv.refund_reference}（登记人：{rv.operator}）
                      </div>
                    )}
                    {!resolved && rv.refund_reference && <p className="mt-2">请核对原退款凭证后重新登记，切勿重复转账。</p>}
                    {needsDispute && <p className="mt-2">原归属依据已失效。请在上方重新核对本次恢复后的退款记录，切勿重复转账。</p>}
                    {!resolved && rv.evidence_state === "confirmed" && !needsDispute && (
                      <div className="mt-3 space-y-2">
                        <Input
                          placeholder="外部退款单号 / 站内转出流水号"
                          value={form.reference}
                          onChange={(e) => setRefundInputs((p) => ({ ...p, [key]: { ...form, reference: e.target.value } }))}
                        />
                        <Input
                          placeholder="核对说明（必填，最多 300 字）"
                          value={form.reason}
                          onChange={(e) => setRefundInputs((p) => ({ ...p, [key]: { ...form, reason: e.target.value } }))}
                        />
                        <Button
                          size="sm"
                          className="w-full"
                          disabled={busyAction !== null || !form.reference.trim() || !form.reason.trim()}
                          loading={busyAction === `refund-${rv.id}`}
                          onClick={() => {
                            setConfirmState({
                              title: "确认登记退款凭证？",
                              description: `将为 ${rv.provider_label} 事件 ${rv.event_id}（${rv.amount} ${rv.currency}）登记退款凭证「${form.reference.trim()}」。请确认已在交易所完成实际退款。`,
                              confirmLabel: "确认登记",
                              run: () =>
                                runPost(`refund-${rv.id}`, `${baseURL}/refund-record`, {
                                  provider: rv.provider,
                                  event_id: rv.event_id,
                                  generation: data.review_generation,
                                  reference: form.reference.trim(),
                                  reason: form.reason.trim(),
                                }),
                            });
                          }}
                        >
                          登记退款凭证
                        </Button>
                      </div>
                    )}
                  </div>
                );
              })}
            </ActionCard>
          )}
          {canRetry && (
            <ActionCard
              icon={<BellRing className="h-4 w-4 text-primary" />}
              title={t("actionRetryTitle")}
              desc="如果商城未确认收到付款通知，可重新发送。商户订单号保持不变。"
            >
              <Input placeholder="重发原因（必填，最多 300 字）" value={retryReason} onChange={(e) => setRetryReason(e.target.value)} />
              <Button
                size="sm"
                className="w-full"
                disabled={busyAction !== null || !retryReason.trim()}
                loading={busyAction === "retry"}
                onClick={() => runPost("retry", `${baseURL}/retry-notify`, { reason: retryReason.trim() })}
              >
                <RotateCcw className="h-3.5 w-3.5" />
                <span>{t("actionRetryBtn")}</span>
              </Button>
            </ActionCard>
          )}
          {data.payment_attempts.length > 0 && (
            <ActionCard
              icon={<History className="h-4 w-4 text-primary" />}
              title={t("actionRescanTitle")}
              desc="买家已付款但查不到入账时，可重新查询付款时段内的交易所流水。"
            >
              <Input placeholder="补查原因（必填，最多 300 字）" value={rescanReason} onChange={(e) => setRescanReason(e.target.value)} />
              <Button
                variant="outline"
                size="sm"
                className="w-full"
                disabled={busyAction !== null || !rescanReason.trim()}
                loading={busyAction === "rescan"}
                onClick={() => runPost("rescan", `${baseURL}/rescan`, { reason: rescanReason.trim() })}
              >
                <FileSearch className="h-3.5 w-3.5" />
                <span>{t("actionRescanBtn")}</span>
              </Button>
            </ActionCard>
          )}
          {(order.status === "READY" || order.status === "EXPIRED") && data.payment_attempts.length > 0 && (
            <ActionCard
              icon={<Wrench className="h-4 w-4 text-warning" />}
              title={t("actionReconcileTitle")}
              desc="过期订单或异常入账核实无误后，可手动关联资金事件编号并核销。"
            >
              <Field label="收款平台">
                <Select value={rec.provider} onChange={(e) => setRec((p) => ({ ...p, provider: e.target.value }))} className="text-xs">
                  {data.providers.map((p) => (
                    <option key={p.key} value={p.key}>
                      {p.name}
                    </option>
                  ))}
                </Select>
              </Field>
              <Input
                placeholder="资金事件编号 (Event ID)"
                value={rec.eventId}
                onChange={(e) => setRec((p) => ({ ...p, eventId: e.target.value }))}
                className="h-8 font-mono-num text-xs"
              />
              <Input
                placeholder="补单核验说明（必填，最多 300 字）"
                value={rec.reason}
                onChange={(e) => setRec((p) => ({ ...p, reason: e.target.value }))}
              />
              <Button
                variant="secondary"
                size="sm"
                className="w-full"
                disabled={busyAction !== null || !rec.eventId.trim() || !rec.reason.trim()}
                loading={busyAction === "reconcile"}
                onClick={() => {
                  setConfirmState({
                    title: "确认执行人工补单？",
                    description: `将把 ${rec.provider.toUpperCase()} 流水 ${rec.eventId.trim()} 关联到订单 ${order.out_trade_no} 并标记为已核销，随后发送付款成功回调。`,
                    confirmLabel: "确认补单核销",
                    run: () =>
                      runPost("reconcile", `${baseURL}/reconcile`, {
                        provider: rec.provider,
                        event_id: rec.eventId.trim(),
                        reason: rec.reason.trim(),
                      }),
                  });
                }}
              >
                {t("actionReconcileBtn")}
              </Button>
            </ActionCard>
          )}
          {(order.status === "PENDING" || order.status === "READY") && (
            <ActionCard
              icon={<CircleX className="h-4 w-4 text-destructive" />}
              title={t("actionCloseTitle")}
              titleClass="text-destructive"
              desc="关闭后停止自动核销，已分配的金额仍会保留至对账窗口结束。"
              className="border-destructive/30"
            >
              <Button
                variant="destructive"
                size="sm"
                className="w-full"
                disabled={busyAction !== null}
                loading={busyAction === "close"}
                onClick={() =>
                  setConfirmState({
                    title: "确定关闭此订单？",
                    description: `关闭订单 ${order.out_trade_no} 后不可撤销，后续入账需人工核对退款。`,
                    confirmLabel: "确认关闭订单",
                    danger: true,
                    run: () => runPost("close", `${baseURL}/close`, {}),
                  })
                }
              >
                {t("actionCloseBtn")}
              </Button>
            </ActionCard>
          )}
          {data.confirmations.length > 0 && (
            <ActionCard icon={<Clock className="h-4 w-4 text-muted-foreground" />} title={t("actionConfirmWindowTitle")}>
              {data.confirmations.map((cf) => (
                <div key={`${cf.provider}-${cf.event_id}`} className="space-y-1 entry text-xs">
                  <div className="flex flex-wrap items-center justify-between gap-1">
                    <span className="font-semibold">{cf.provider_label}</span>
                    <Badge variant={cf.state === "resolved" ? "success" : "warning"}>{cf.state_label}</Badge>
                  </div>
                  <div className="font-mono-num text-xs wrap-anywhere">事件：{cf.event_id}</div>
                  <div className="font-mono-num text-xs text-muted-foreground">截止 {cf.deadline}</div>
                </div>
              ))}
            </ActionCard>
          )}
        </div>
      </div>

      <ConfirmDialog
        open={Boolean(confirmState)}
        title={confirmState?.title || ""}
        description={confirmState?.description || ""}
        confirmLabel={confirmState?.confirmLabel || "确认"}
        danger={confirmState?.danger}
        loading={Boolean(busyAction)}
        onOpenChange={(open) => !open && setConfirmState(null)}
        onConfirm={() => {
          void confirmState?.run();
        }}
      />
    </div>
  );
}
