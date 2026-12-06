import React, { useState } from "react";
import {
  AlertTriangle,
  ArrowLeft,
  BellRing,
  CheckCircle2,
  ChevronDown,
  ChevronUp,
  Clock,
  FileSearch,
  History,
  RefreshCw,
  RotateCcw,
  ShieldAlert,
  Wrench,
  XCircle,
} from "lucide-react";
import { postForm } from "../lib/api";
import type { OrderDetailData } from "../lib/types";
import {
  Badge,
  Button,
  Card,
  ConfirmModal,
  CopyButton,
  Input,
  OrderStatusBadge,
  cn,
  useToast,
} from "../components/ui";

export function AdminOrderDetail({
  data,
  adminPath,
  onNavigate,
  onRefresh,
}: {
  data: OrderDetailData;
  adminPath: string;
  onNavigate: (url: string) => void;
  onRefresh: () => void;
}) {
  const { order } = data;
  const toast = useToast();
  const baseURL = `${adminPath}/orders/${encodeURIComponent(order.trade_no)}`;

  // Action states
  const [busyAction, setBusyAction] = useState<string | null>(null);
  const [confirmState, setConfirmState] = useState<{
    title: string;
    description: string;
    confirmLabel: string;
    danger?: boolean;
    run: () => Promise<void>;
  } | null>(null);

  // Forms
  const [retryReason, setRetryReason] = useState("");
  const [rescanReason, setRescanReason] = useState("");
  const [recProvider, setRecProvider] = useState(
    order.provider || data.providers[0]?.key || "binance"
  );
  const [recEventId, setRecEventId] = useState("");
  const [recReason, setRecReason] = useState("");
  const [refundInputs, setRefundInputs] = useState<
    Record<string, { reference: string; reason: string }>
  >({});
  const [expandedTx, setExpandedTx] = useState<Record<string, boolean>>({});

  const runPost = async (
    key: string,
    endpoint: string,
    fields: Record<string, string | undefined>
  ) => {
    setBusyAction(key);
    try {
      const res = await postForm(endpoint, { csrf: data.base.csrf, ...fields });
      if (res.data.ok) {
        toast.push(res.data.warn ? "warn" : "success", res.data.message || "操作成功");
        onRefresh();
      } else {
        toast.push("error", res.data.message || "操作失败，请核对信息后重试");
      }
    } catch {
      toast.push("error", "网络异常，请刷新页面后重试");
    } finally {
      setBusyAction(null);
      setConfirmState(null);
    }
  };

  const canClose = order.status === "PENDING" || order.status === "READY";
  const canRetryNotify = order.status === "PAID";
  const canReconcile = order.status !== "PAID" && order.status !== "CANCELED";
  const canRescan = order.provider !== "" || data.payment_attempts.length > 0;

  return (
    <div className="space-y-6">
      {/* Top breadcrumb & actions */}
      <div className="flex flex-wrap items-center justify-between gap-3">
        <div className="flex items-center gap-3">
          <Button
            variant="outline"
            size="sm"
            onClick={() => onNavigate(`${adminPath}/orders`)}
          >
            <ArrowLeft className="h-3.5 w-3.5" />
            <span>返回列表</span>
          </Button>
          <div>
            <div className="flex items-center gap-2.5">
              <h1 className="text-xl font-bold tracking-tight text-slate-900 dark:text-white">
                订单详情
              </h1>
              <OrderStatusBadge status={order.status} />
            </div>
            <p className="mt-0.5 font-mono-num text-xs text-slate-500 dark:text-slate-400">
              {order.out_trade_no}
            </p>
          </div>
        </div>
        <Button variant="outline" size="sm" onClick={onRefresh}>
          <RefreshCw className="h-3.5 w-3.5" />
          <span>刷新状态</span>
        </Button>
      </div>

      {/* Uncovered Cancellation Warning */}
      {(data.uncovered_cancellation_receipts > 0 || !data.refund_review_generation_current) &&
        data.cancellation_reviews.length > 0 && (
          <div className="flex items-start gap-3 rounded-2xl border border-amber-200 bg-amber-50/90 px-4 py-3.5 text-sm text-amber-900 dark:border-amber-500/25 dark:bg-amber-500/10 dark:text-amber-200">
            <AlertTriangle className="mt-0.5 h-4 w-4 shrink-0 text-amber-600 dark:text-amber-400" />
            <div>
              {data.uncovered_cancellation_receipts > 0 && (
                <span>
                  该已取消订单有 <strong>{data.uncovered_cancellation_receipts}</strong>{" "}
                  笔已确认入账尚未登记退款凭证，请核实后在右侧登记退款单号。
                </span>
              )}
              {!data.refund_review_generation_current && (
                <span className="ml-1">取消同步版本落后，部分历史入账可能仍在补扫中。</span>
              )}
            </div>
          </div>
        )}

      {/* Hero Order Summary Card */}
      <Card className="p-5 sm:p-6">
        <div className="grid grid-cols-1 gap-5 md:grid-cols-3">
          {/* Amount Hero */}
          <div className="rounded-xl border border-slate-200/80 bg-slate-50/70 p-4 dark:border-white/8 dark:bg-white/4">
            <div className="text-[11px] font-semibold tracking-wider text-slate-500 uppercase dark:text-slate-400">
              应付金额 / 原价
            </div>
            <div className="mt-2 flex items-baseline gap-2">
              {order.has_pay ? (
                <>
                  <span className="font-mono-num text-2xl font-bold text-slate-900 dark:text-white">
                    {order.pay_amount}
                  </span>
                  <span className="text-xs font-semibold text-emerald-600 dark:text-emerald-400">
                    {order.currency}
                  </span>
                </>
              ) : (
                <span className="text-lg font-semibold text-slate-400">尚未选定方式</span>
              )}
            </div>
            <div className="mt-1.5 font-mono-num text-xs text-slate-500 dark:text-slate-400">
              商户原价：${order.original} USD
            </div>
          </div>

          {/* Order Identifiers */}
          <div className="space-y-2.5 md:col-span-2">
            <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
              <div className="rounded-xl border border-slate-100 bg-slate-50/50 px-3.5 py-2.5 dark:border-white/6 dark:bg-white/3">
                <div className="text-[11px] text-slate-400">商户订单号 (out_trade_no)</div>
                <div className="mt-1 flex items-center justify-between gap-2">
                  <span className="font-mono-num text-xs font-semibold text-slate-800 break-all dark:text-slate-100">
                    {order.out_trade_no}
                  </span>
                  <CopyButton value={order.out_trade_no} size="xs" variant="ghost" label="复制" />
                </div>
              </div>
              <div className="rounded-xl border border-slate-100 bg-slate-50/50 px-3.5 py-2.5 dark:border-white/6 dark:bg-white/3">
                <div className="text-[11px] text-slate-400">网关单号 (trade_no)</div>
                <div className="mt-1 flex items-center justify-between gap-2">
                  <span className="font-mono-num text-xs font-semibold text-slate-800 break-all dark:text-slate-100">
                    {order.trade_no}
                  </span>
                  <CopyButton value={order.trade_no} size="xs" variant="ghost" label="复制" />
                </div>
              </div>
            </div>

            <div className="grid grid-cols-2 gap-3 pt-1 text-xs sm:grid-cols-4">
              <div>
                <div className="text-[11px] text-slate-400">商品名称</div>
                <div className="mt-0.5 font-medium text-slate-800 truncate dark:text-slate-200">
                  {order.name || "—"}
                </div>
              </div>
              <div>
                <div className="text-[11px] text-slate-400">收款通道与 UID</div>
                <div className="mt-0.5 font-medium text-slate-800 dark:text-slate-200">
                  {order.provider_label || "未选择"}
                  {order.receiver ? ` · ${order.receiver}` : ""}
                </div>
              </div>
              <div>
                <div className="text-[11px] text-slate-400">创建时间</div>
                <div className="mt-0.5 font-mono-num text-slate-600 dark:text-slate-300">
                  {order.created_at}
                </div>
              </div>
              <div>
                <div className="text-[11px] text-slate-400">
                  {order.paid_at ? "核销时间" : "到期时间"}
                </div>
                <div className="mt-0.5 font-mono-num text-slate-600 dark:text-slate-300">
                  {order.paid_at || order.expires_at}
                </div>
              </div>
            </div>
          </div>
        </div>
      </Card>

      {/* Main 2-Column Workspace */}
      <div className="grid grid-cols-1 gap-6 xl:grid-cols-12">
        {/* Left Column: Evidence, Attempts, Callbacks, Logs (7 cols) */}
        <div className="space-y-5 xl:col-span-7">
          {/* Payment Attempts */}
          <Card className="p-5">
            <div className="flex items-center justify-between">
              <h2 className="text-sm font-semibold text-slate-900 dark:text-white">
                付款指令记录
              </h2>
              <Badge tone="neutral">{data.payment_attempts.length} 条</Badge>
            </div>
            {data.payment_attempts.length === 0 ? (
              <p className="mt-3 text-xs text-slate-400">买家尚未在收银台选定付款方式。</p>
            ) : (
              <div className="mt-3 space-y-2.5">
                {data.payment_attempts.map((a, i) => (
                  <div
                    key={i}
                    className="flex flex-wrap items-center justify-between gap-2 rounded-xl border border-slate-100 bg-slate-50/70 px-3.5 py-2.5 text-xs dark:border-white/6 dark:bg-white/3"
                  >
                    <div>
                      <span className="font-semibold text-slate-800 dark:text-slate-100">
                        {a.provider_label}
                      </span>
                      <span className="mx-1.5 text-slate-300 dark:text-slate-600">·</span>
                      <span className="font-mono-num font-semibold text-emerald-700 dark:text-emerald-400">
                        {a.amount} {a.currency}
                      </span>
                      <div className="mt-0.5 font-mono-num text-[11px] text-slate-400">
                        收款号：{a.receiver}
                      </div>
                    </div>
                    <div className="text-right font-mono-num text-[11px] text-slate-500 dark:text-slate-400">
                      <div>选定：{a.selected_at}</div>
                      <div>到期：{a.expires_at}</div>
                    </div>
                  </div>
                ))}
              </div>
            )}
          </Card>

          {/* Transactions */}
          <Card className="p-5">
            <div className="flex items-center justify-between">
              <h2 className="text-sm font-semibold text-slate-900 dark:text-white">
                关联到账流水
              </h2>
              <Badge tone={data.transactions.length > 0 ? "emerald" : "neutral"}>
                {data.transactions.length} 笔
              </Badge>
            </div>
            {data.transactions.length === 0 ? (
              <p className="mt-3 text-xs text-slate-400">暂无匹配到此订单的站内入账流水。</p>
            ) : (
              <div className="mt-3 space-y-3">
                {data.transactions.map((tx) => {
                  const key = `${tx.provider}-${tx.event_id}`;
                  const open = !!expandedTx[key];
                  return (
                    <div
                      key={key}
                      className="rounded-xl border border-slate-200/80 bg-slate-50/60 p-3.5 text-xs dark:border-white/8 dark:bg-white/3"
                    >
                      <div className="flex flex-wrap items-start justify-between gap-2">
                        <div className="min-w-0">
                          <div className="flex flex-wrap items-center gap-2">
                            <span className="font-semibold text-slate-900 dark:text-white">
                              {tx.provider_label}
                            </span>
                            <Badge tone={tx.state === "confirmed" ? "emerald" : "amber"}>
                              {tx.state_label}
                            </Badge>
                            {tx.claimed && <Badge tone="blue">已核销绑定</Badge>}
                          </div>
                          <div className="mt-1 font-mono-num text-[11px] text-slate-500 break-all">
                            事件：{tx.event_id}
                          </div>
                          {tx.reference && (
                            <div className="mt-0.5 font-mono-num text-[11px] text-slate-400 break-all">
                              参考号：{tx.reference}
                            </div>
                          )}
                        </div>
                        <div className="text-right">
                          <div className="font-mono-num text-sm font-bold text-slate-900 dark:text-white">
                            {tx.amount_uncertain ? "金额待核对" : `${tx.amount} ${tx.currency}`}
                          </div>
                          <div className="mt-0.5 font-mono-num text-[11px] text-slate-400">
                            {tx.occurred_at}
                          </div>
                        </div>
                      </div>

                      {tx.reason_label && (
                        <div className="mt-2 rounded-lg bg-amber-50 px-2.5 py-1.5 text-[11px] text-amber-800 dark:bg-amber-500/12 dark:text-amber-300">
                          说明：{tx.reason_label}
                        </div>
                      )}

                      {(tx.raw_amount || tx.assets) && (
                        <div className="mt-2">
                          <button
                            type="button"
                            onClick={() =>
                              setExpandedTx((prev) => ({ ...prev, [key]: !prev[key] }))
                            }
                            className="inline-flex items-center gap-1 text-[11px] font-medium text-slate-500 hover:text-slate-800 dark:text-slate-400 dark:hover:text-slate-200 cursor-pointer"
                          >
                            {open ? (
                              <ChevronUp className="h-3.5 w-3.5" />
                            ) : (
                              <ChevronDown className="h-3.5 w-3.5" />
                            )}
                            <span>{open ? "收起原始字段" : "展开原始金额/资产明细"}</span>
                          </button>
                          {open && (
                            <pre className="mt-2 overflow-x-auto rounded-lg bg-slate-900 p-2.5 font-mono-num text-[11px] text-slate-200">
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
          </Card>

          {/* Merchant Callbacks & Delivery Logs */}
          <Card className="p-5">
            <div className="flex items-center justify-between">
              <h2 className="text-sm font-semibold text-slate-900 dark:text-white">
                商户回调与投递日志
              </h2>
              <Badge tone="neutral">{data.logs.length} 次尝试</Badge>
            </div>

            {data.callbacks.length > 0 && (
              <div className="mt-3 space-y-2">
                {data.callbacks.map((cb, idx) => (
                  <div
                    key={idx}
                    className="flex flex-wrap items-center justify-between gap-2 rounded-xl border border-slate-100 bg-slate-50/70 px-3.5 py-2.5 text-xs dark:border-white/6 dark:bg-white/3"
                  >
                    <div className="flex items-center gap-2">
                      <Badge
                        tone={
                          cb.delivered
                            ? "emerald"
                            : cb.state === "exhausted"
                              ? "danger"
                              : "amber"
                        }
                      >
                        {cb.delivered ? "已确认送达" : cb.state_label}
                      </Badge>
                      <span className="font-mono-num text-slate-500">
                        已尝试 {cb.attempts} 次
                      </span>
                    </div>
                    <div className="font-mono-num text-[11px] text-slate-500">
                      {cb.delivered
                        ? `送达：${cb.delivered_at}`
                        : cb.next_at
                          ? `下次重试：${cb.next_at}`
                          : "等待调度"}
                    </div>
                    {cb.last_error_label && !cb.delivered && (
                      <div className="w-full text-[11px] text-rose-600 dark:text-rose-400">
                        最近失败：{cb.last_error_label}
                      </div>
                    )}
                  </div>
                ))}
              </div>
            )}

            {data.logs.length > 0 ? (
              <div className="mt-3.5 space-y-2 border-t border-slate-100 pt-3.5 dark:border-white/6">
                {data.logs.map((l, idx) => (
                  <div
                    key={idx}
                    className="flex items-start justify-between gap-3 rounded-lg px-2 py-1.5 text-xs hover:bg-slate-50 dark:hover:bg-white/3"
                  >
                    <div className="flex items-start gap-2 min-w-0">
                      {l.success ? (
                        <CheckCircle2 className="mt-0.5 h-3.5 w-3.5 shrink-0 text-emerald-500" />
                      ) : (
                        <XCircle className="mt-0.5 h-3.5 w-3.5 shrink-0 text-rose-500" />
                      )}
                      <div className="min-w-0">
                        <span className="font-medium text-slate-800 dark:text-slate-200">
                          第 {l.attempt} 次投递 · HTTP {l.status_code || "—"}
                        </span>
                        {l.error_label && (
                          <div className="mt-0.5 text-[11px] text-rose-600 break-words dark:text-rose-400">
                            {l.error_label}
                          </div>
                        )}
                      </div>
                    </div>
                    <span className="shrink-0 font-mono-num text-[11px] text-slate-400">
                      {l.created_at}
                    </span>
                  </div>
                ))}
              </div>
            ) : (
              data.callbacks.length === 0 && (
                <p className="mt-3 text-xs text-slate-400">
                  订单核销后将自动向商城 notify_url 发送回调通知。
                </p>
              )
            )}
          </Card>

          {/* Audit Trails (Historical Scans / Payment Recoveries / Callback Recoveries) */}
          {(data.historical_scans.length > 0 ||
            data.payment_recoveries.length > 0 ||
            data.recoveries.length > 0 ||
            data.cancellation_review_audits.length > 0) && (
            <Card className="p-5 space-y-4">
              <h2 className="text-sm font-semibold text-slate-900 dark:text-white">
                运维与审计记录
              </h2>

              {data.historical_scans.length > 0 && (
                <div>
                  <div className="mb-2 text-[11px] font-semibold text-slate-400 uppercase">
                    历史补查任务
                  </div>
                  <div className="space-y-1.5 text-xs">
                    {data.historical_scans.map((hs, idx) => (
                      <div
                        key={idx}
                        className="flex flex-wrap items-center justify-between gap-2 rounded-lg bg-slate-50 px-3 py-2 dark:bg-white/4"
                      >
                        <div className="flex items-center gap-2">
                          <Badge tone={hs.state === "completed" ? "emerald" : "blue"}>
                            {hs.state_label}
                          </Badge>
                          <span className="font-medium text-slate-700 dark:text-slate-200">
                            {hs.provider_label}
                          </span>
                          <span className="text-slate-400">
                            {hs.automatic ? "自动触发" : `操作人：${hs.operator}`}
                          </span>
                        </div>
                        <span className="font-mono-num text-[11px] text-slate-400">
                          水位 {hs.cursor}
                        </span>
                        {hs.last_error && (
                          <div className="w-full text-[11px] text-rose-600 dark:text-rose-400">
                            {hs.last_error}
                          </div>
                        )}
                      </div>
                    ))}
                  </div>
                </div>
              )}

              {data.payment_recoveries.length > 0 && (
                <div>
                  <div className="mb-2 text-[11px] font-semibold text-slate-400 uppercase">
                    人工补单记录
                  </div>
                  <div className="space-y-1.5 text-xs">
                    {data.payment_recoveries.map((pr, idx) => (
                      <div
                        key={idx}
                        className="rounded-lg bg-slate-50 px-3 py-2 dark:bg-white/4"
                      >
                        <div className="flex items-center justify-between">
                          <span className="font-medium text-slate-800 dark:text-slate-200">
                            {pr.provider_label} · {pr.event_id}
                          </span>
                          <span className="font-mono-num text-[11px] text-slate-400">
                            {pr.created_at}
                          </span>
                        </div>
                        <div className="mt-0.5 text-[11px] text-slate-500">
                          操作人：{pr.operator} {pr.reason ? `· 备注：${pr.reason}` : ""}
                        </div>
                      </div>
                    ))}
                  </div>
                </div>
              )}

              {data.recoveries.length > 0 && (
                <div>
                  <div className="mb-2 text-[11px] font-semibold text-slate-400 uppercase">
                    手动重发回调记录
                  </div>
                  <div className="space-y-1.5 text-xs">
                    {data.recoveries.map((r, idx) => (
                      <div
                        key={idx}
                        className="flex items-center justify-between rounded-lg bg-slate-50 px-3 py-2 dark:bg-white/4"
                      >
                        <span className="text-slate-700 dark:text-slate-300">
                          {r.operator} 重置通知（原尝试 {r.previous_attempts} 次）
                          {r.reason ? ` · ${r.reason}` : ""}
                        </span>
                        <span className="font-mono-num text-[11px] text-slate-400">
                          {r.created_at}
                        </span>
                      </div>
                    ))}
                  </div>
                </div>
              )}

              {data.cancellation_review_audits.length > 0 && (
                <div>
                  <div className="mb-2 text-[11px] font-semibold text-slate-400 uppercase">
                    退款凭证登记记录
                  </div>
                  <div className="space-y-1.5 text-xs">
                    {data.cancellation_review_audits.map((ra, idx) => (
                      <div
                        key={idx}
                        className="rounded-lg bg-slate-50 px-3 py-2 dark:bg-white/4"
                      >
                        <div className="flex items-center justify-between">
                          <span className="font-mono-num font-semibold text-emerald-700 dark:text-emerald-400">
                            凭证：{ra.refund_reference}
                          </span>
                          <span className="font-mono-num text-[11px] text-slate-400">
                            {ra.created_at}
                          </span>
                        </div>
                        <div className="mt-0.5 text-[11px] text-slate-500">
                          操作人：{ra.operator} {ra.reason ? `· ${ra.reason}` : ""}
                        </div>
                      </div>
                    ))}
                  </div>
                </div>
              )}
            </Card>
          )}
        </div>

        {/* Right Column: Contextual Operator Actions (5 cols) */}
        <div className="space-y-4 xl:col-span-5">
          {/* Cancellation Refund Review Action Cards */}
          {data.cancellation_reviews.length > 0 && (
            <Card className="border-amber-200/80 p-5 dark:border-amber-500/25">
              <div className="flex items-center gap-2 text-amber-800 dark:text-amber-300">
                <ShieldAlert className="h-4 w-4" />
                <h3 className="text-sm font-semibold">已取消订单入账退款登记</h3>
              </div>
              <div className="mt-3.5 space-y-3">
                {data.cancellation_reviews.map((rv) => {
                  const key = `${rv.provider}-${rv.event_id}`;
                  const form = refundInputs[key] || { reference: "", reason: "" };
                  const resolved = rv.state === "resolved";
                  return (
                    <div
                      key={rv.id}
                      className="rounded-xl border border-slate-200/80 bg-slate-50/70 p-3.5 text-xs dark:border-white/8 dark:bg-white/4"
                    >
                      <div className="flex items-center justify-between gap-2">
                        <span className="font-semibold text-slate-900 dark:text-white">
                          {rv.provider_label} · {rv.amount} {rv.currency}
                        </span>
                        <Badge tone={resolved ? "emerald" : "amber"}>
                          {resolved ? "已登记退款" : rv.evidence_state_label}
                        </Badge>
                      </div>
                      <div className="mt-1 font-mono-num text-[11px] text-slate-500 break-all">
                        事件：{rv.event_id}
                      </div>
                      {resolved ? (
                        <div className="mt-2 rounded-lg bg-emerald-50 px-2.5 py-1.5 text-[11px] text-emerald-800 dark:bg-emerald-500/12 dark:text-emerald-300">
                          退款凭证：{rv.refund_reference}（登记人：{rv.operator}）
                        </div>
                      ) : (
                        <div className="mt-3 space-y-2">
                          <Input
                            placeholder="外部退款单号 / 站内转出流水号"
                            value={form.reference}
                            onChange={(e) =>
                              setRefundInputs((prev) => ({
                                ...prev,
                                [key]: { ...form, reference: e.target.value },
                              }))
                            }
                            className="h-9 text-xs"
                          />
                          <Input
                            placeholder="核对备注（选填）"
                            value={form.reason}
                            onChange={(e) =>
                              setRefundInputs((prev) => ({
                                ...prev,
                                [key]: { ...form, reason: e.target.value },
                              }))
                            }
                            className="h-9 text-xs"
                          />
                          <Button
                            size="sm"
                            variant="primary"
                            className="w-full"
                            loading={busyAction === `refund-${rv.id}`}
                            onClick={() => {
                              if (!form.reference.trim()) {
                                toast.push("warn", "请填写外部退款凭证号");
                                return;
                              }
                              setConfirmState({
                                title: "确认登记退款凭证？",
                                description: `将为 ${rv.provider_label} 事件 ${rv.event_id}（${rv.amount} ${rv.currency}）登记退款凭证「${form.reference.trim()}」。请确认已在交易所完成实际退款。`,
                                confirmLabel: "确认登记",
                                run: () =>
                                  runPost(`refund-${rv.id}`, `${baseURL}/refund-record`, {
                                    provider: rv.provider,
                                    event_id: rv.event_id,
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
              </div>
            </Card>
          )}

          {/* Retry Merchant Callback */}
          {canRetryNotify && (
            <Card className="p-5">
              <div className="flex items-center gap-2 text-slate-900 dark:text-white">
                <BellRing className="h-4 w-4 text-emerald-600 dark:text-emerald-400" />
                <h3 className="text-sm font-semibold">重发商户回调</h3>
              </div>
              <p className="mt-1.5 text-xs leading-relaxed text-slate-500 dark:text-slate-400">
                若商城因网络波动或接口维护未能确认到账，可立即重新安排投递（保持原商户订单号不变）。
              </p>
              <div className="mt-3 space-y-2.5">
                <Input
                  placeholder="重发备注（选填，记入审计日志）"
                  value={retryReason}
                  onChange={(e) => setRetryReason(e.target.value)}
                  className="h-9 text-xs"
                />
                <Button
                  variant="primary"
                  size="sm"
                  className="w-full"
                  loading={busyAction === "retry"}
                  onClick={() =>
                    runPost("retry", `${baseURL}/retry-notify`, {
                      reason: retryReason.trim(),
                    })
                  }
                >
                  <RotateCcw className="h-3.5 w-3.5" />
                  <span>立即重发回调</span>
                </Button>
              </div>
            </Card>
          )}

          {/* Historical Rescan */}
          {canRescan && (
            <Card className="p-5">
              <div className="flex items-center gap-2 text-slate-900 dark:text-white">
                <History className="h-4 w-4 text-sky-600 dark:text-sky-400" />
                <h3 className="text-sm font-semibold">历史到账补查</h3>
              </div>
              <p className="mt-1.5 text-xs leading-relaxed text-slate-500 dark:text-slate-400">
                若买家反馈已付款但错过轮询窗口，可提交历史窗口补扫任务拉取该订单时间段内的交易所入账流水。
              </p>
              <div className="mt-3 space-y-2.5">
                <Input
                  placeholder="补查原因（选填）"
                  value={rescanReason}
                  onChange={(e) => setRescanReason(e.target.value)}
                  className="h-9 text-xs"
                />
                <Button
                  variant="outline"
                  size="sm"
                  className="w-full"
                  loading={busyAction === "rescan"}
                  onClick={() =>
                    runPost("rescan", `${baseURL}/rescan`, {
                      reason: rescanReason.trim(),
                    })
                  }
                >
                  <FileSearch className="h-3.5 w-3.5" />
                  <span>提交历史补查</span>
                </Button>
              </div>
            </Card>
          )}

          {/* Manual Reconcile */}
          {canReconcile && (
            <Card className="p-5">
              <div className="flex items-center gap-2 text-slate-900 dark:text-white">
                <Wrench className="h-4 w-4 text-amber-600 dark:text-amber-400" />
                <h3 className="text-sm font-semibold">按已验证流水补单</h3>
              </div>
              <p className="mt-1.5 text-xs leading-relaxed text-slate-500 dark:text-slate-400">
                当过期订单或异常入账已在流水表中核验属实时，可输入平台与资金事件编号手动关联并核销。
              </p>
              <div className="mt-3 space-y-2.5">
                <div>
                  <label className="mb-1 block text-[11px] font-medium text-slate-500">
                    收款平台
                  </label>
                  <select
                    value={recProvider}
                    onChange={(e) => setRecProvider(e.target.value)}
                    className="h-9 w-full rounded-lg border border-slate-200 bg-white px-3 text-xs text-slate-900 focus:border-emerald-500 focus:outline-none dark:border-white/12 dark:bg-[#131a29] dark:text-slate-100"
                  >
                    {data.providers.map((p) => (
                      <option key={p.key} value={p.key}>
                        {p.name}
                      </option>
                    ))}
                  </select>
                </div>
                <Input
                  placeholder="资金事件编号 (Event ID)"
                  value={recEventId}
                  onChange={(e) => setRecEventId(e.target.value)}
                  className="h-9 font-mono-num text-xs"
                />
                <Input
                  placeholder="补单核验说明（建议填写）"
                  value={recReason}
                  onChange={(e) => setRecReason(e.target.value)}
                  className="h-9 text-xs"
                />
                <Button
                  variant="secondary"
                  size="sm"
                  className="w-full"
                  loading={busyAction === "reconcile"}
                  onClick={() => {
                    if (!recEventId.trim()) {
                      toast.push("warn", "请填写资金事件编号 (Event ID)");
                      return;
                    }
                    setConfirmState({
                      title: "确认执行人工补单？",
                      description: `将把 ${recProvider.toUpperCase()} 流水 ${recEventId.trim()} 关联到订单 ${order.out_trade_no} 并标记为已核销，随后向商城发送付款成功回调。`,
                      confirmLabel: "确认补单核销",
                      run: () =>
                        runPost("reconcile", `${baseURL}/reconcile`, {
                          provider: recProvider,
                          event_id: recEventId.trim(),
                          reason: recReason.trim(),
                        }),
                    });
                  }}
                >
                  执行补单核销
                </Button>
              </div>
            </Card>
          )}

          {/* Danger Zone: Close Order */}
          {canClose && (
            <Card className="border-rose-200/80 p-5 dark:border-rose-500/20">
              <div className="flex items-center gap-2 text-rose-700 dark:text-rose-400">
                <XCircle className="h-4 w-4" />
                <h3 className="text-sm font-semibold">危险操作 · 关闭订单</h3>
              </div>
              <p className="mt-1.5 text-xs leading-relaxed text-slate-500 dark:text-slate-400">
                关闭后订单立即变为「已取消」状态并释放尾差槽位，后续任何站内入账都不会再自动核销。
              </p>
              <Button
                variant="danger"
                size="sm"
                className="mt-3 w-full"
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
                关闭此订单
              </Button>
            </Card>
          )}

          {/* Confirmations info if present */}
          {data.confirmations.length > 0 && (
            <Card className="p-5">
              <div className="flex items-center gap-2 text-slate-900 dark:text-white">
                <Clock className="h-4 w-4 text-slate-400" />
                <h3 className="text-sm font-semibold">入账确认观察窗</h3>
              </div>
              <div className="mt-2.5 space-y-2 text-xs">
                {data.confirmations.map((cf, i) => (
                  <div
                    key={i}
                    className="flex items-center justify-between rounded-lg bg-slate-50 px-3 py-2 dark:bg-white/4"
                  >
                    <Badge tone={cf.state === "confirmed" ? "emerald" : "amber"}>
                      {cf.state_label}
                    </Badge>
                    <span className="font-mono-num text-[11px] text-slate-500">
                      截止 {cf.deadline}
                    </span>
                  </div>
                ))}
              </div>
            </Card>
          )}
        </div>
      </div>

      {/* Shared Confirm Modal */}
      <ConfirmModal
        open={Boolean(confirmState)}
        title={confirmState?.title || ""}
        description={confirmState?.description || ""}
        confirmLabel={confirmState?.confirmLabel || "确认"}
        danger={confirmState?.danger}
        loading={Boolean(busyAction)}
        onCancel={() => setConfirmState(null)}
        onConfirm={() => {
          void confirmState?.run();
        }}
      />
    </div>
  );
}
