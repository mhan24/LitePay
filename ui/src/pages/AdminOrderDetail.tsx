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
import { toast } from "sonner";
import { postForm } from "../lib/api";
import type { OrderDetailData } from "../lib/types";
import { Badge } from "../components/ui/badge";
import { Button } from "../components/ui/button";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "../components/ui/card";
import { Input } from "../components/ui/input";
import { Label } from "../components/ui/label";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "../components/ui/select";
import { Separator } from "../components/ui/separator";
import { ConfirmDialog, CopyButton, OrderStatusBadge } from "../components/ui/shared";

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
        if (res.data.warn) toast.warning(res.data.message || "操作完成");
        else toast.success(res.data.message || "操作成功");
        onRefresh();
      } else {
        toast.error(res.data.message || "操作失败，请核对信息后重试");
      }
    } catch {
      toast.error("网络异常，请刷新页面后重试");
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
      {/* Header */}
      <div className="flex flex-wrap items-center justify-between gap-3">
        <div className="flex items-center gap-3">
          <Button variant="outline" size="sm" onClick={() => onNavigate(`${adminPath}/orders`)}>
            <ArrowLeft className="h-3.5 w-3.5" />
            <span>返回列表</span>
          </Button>
          <div>
            <div className="flex items-center gap-2.5">
              <h1 className="text-xl font-bold tracking-tight text-foreground">订单详情</h1>
              <OrderStatusBadge status={order.status} />
            </div>
            <p className="mt-0.5 font-mono-num text-xs text-muted-foreground">
              {order.out_trade_no}
            </p>
          </div>
        </div>
        <Button variant="outline" size="sm" onClick={onRefresh}>
          <RefreshCw className="h-3.5 w-3.5" />
          <span>刷新状态</span>
        </Button>
      </div>

      {/* Uncovered Cancellation Banner */}
      {(data.uncovered_cancellation_receipts > 0 || !data.refund_review_generation_current) &&
        data.cancellation_reviews.length > 0 && (
          <div className="flex items-start gap-2.5 rounded-xl border border-[#f5a623]/35 bg-[#fff7e6] px-4 py-3 text-xs text-[#7c4700] dark:border-amber-500/25 dark:bg-amber-500/10 dark:text-amber-200">
            <AlertTriangle className="mt-0.5 h-4 w-4 shrink-0 text-[#d97706] dark:text-amber-400" />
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
          <div className="rounded-xl border border-primary/20 bg-accent/45 p-4 dark:bg-primary/10">
            <div className="text-[11px] font-semibold tracking-wider text-primary uppercase">
              应付金额 / 原价
            </div>
            <div className="mt-2 flex items-baseline gap-2">
              {order.has_pay ? (
                <>
                  <span className="font-mono-num text-2xl font-bold text-foreground">
                    {order.pay_amount}
                  </span>
                  <span className="text-xs font-semibold text-primary">{order.currency}</span>
                </>
              ) : (
                <span className="text-lg font-semibold text-muted-foreground">尚未选定方式</span>
              )}
            </div>
            <div className="mt-1.5 font-mono-num text-xs text-muted-foreground">
              商户原价：${order.original} USD
            </div>
          </div>

          <div className="space-y-3 md:col-span-2">
            <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
              <div className="rounded-lg border border-border bg-muted/40 px-3.5 py-2.5">
                <div className="text-[11px] text-muted-foreground">商户订单号 (out_trade_no)</div>
                <div className="mt-1 flex items-center justify-between gap-2">
                  <span className="font-mono-num text-xs font-semibold text-foreground break-all">
                    {order.out_trade_no}
                  </span>
                  <CopyButton value={order.out_trade_no} size="xs" variant="ghost" />
                </div>
              </div>
              <div className="rounded-lg border border-border bg-muted/40 px-3.5 py-2.5">
                <div className="text-[11px] text-muted-foreground">网关单号 (trade_no)</div>
                <div className="mt-1 flex items-center justify-between gap-2">
                  <span className="font-mono-num text-xs font-semibold text-foreground break-all">
                    {order.trade_no}
                  </span>
                  <CopyButton value={order.trade_no} size="xs" variant="ghost" />
                </div>
              </div>
            </div>

            <div className="grid grid-cols-2 gap-3 pt-1 text-xs sm:grid-cols-4">
              <div>
                <div className="text-[11px] text-muted-foreground">商品名称</div>
                <div className="mt-0.5 truncate font-medium text-foreground">
                  {order.name || "—"}
                </div>
              </div>
              <div>
                <div className="text-[11px] text-muted-foreground">收款通道与 UID</div>
                <div className="mt-0.5 font-medium text-foreground">
                  {order.provider_label || "未选择"}
                  {order.receiver ? ` · ${order.receiver}` : ""}
                </div>
              </div>
              <div>
                <div className="text-[11px] text-muted-foreground">创建时间</div>
                <div className="mt-0.5 font-mono-num text-muted-foreground">{order.created_at}</div>
              </div>
              <div>
                <div className="text-[11px] text-muted-foreground">
                  {order.paid_at ? "核销时间" : "到期时间"}
                </div>
                <div className="mt-0.5 font-mono-num text-muted-foreground">
                  {order.paid_at || order.expires_at}
                </div>
              </div>
            </div>
          </div>
        </div>
      </Card>

      {/* Main 2-Column Workspace */}
      <div className="grid grid-cols-1 gap-6 xl:grid-cols-12">
        {/* Left: Attempts, Transactions, Callbacks, Logs (7 cols) */}
        <div className="space-y-5 xl:col-span-7">
          <Card>
            <CardHeader className="flex-row items-center justify-between space-y-0 pb-3">
              <CardTitle>付款指令记录</CardTitle>
              <Badge variant="secondary">{data.payment_attempts.length} 条</Badge>
            </CardHeader>
            <CardContent>
              {data.payment_attempts.length === 0 ? (
                <p className="text-xs text-muted-foreground">买家尚未在收银台选定付款方式。</p>
              ) : (
                <div className="space-y-2.5">
                  {data.payment_attempts.map((a, i) => (
                    <div
                      key={i}
                      className="flex flex-wrap items-center justify-between gap-2 rounded-lg border border-border bg-muted/40 px-3.5 py-2.5 text-xs"
                    >
                      <div>
                        <span className="font-semibold text-foreground">{a.provider_label}</span>
                        <span className="mx-1.5 text-muted-foreground">·</span>
                        <span className="font-mono-num font-semibold text-primary">
                          {a.amount} {a.currency}
                        </span>
                        <div className="mt-0.5 font-mono-num text-[11px] text-muted-foreground">
                          收款号：{a.receiver}
                        </div>
                      </div>
                      <div className="text-right font-mono-num text-[11px] text-muted-foreground">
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
            <CardHeader className="flex-row items-center justify-between space-y-0 pb-3">
              <CardTitle>关联到账流水</CardTitle>
              <Badge variant={data.transactions.length > 0 ? "success" : "secondary"}>
                {data.transactions.length} 笔
              </Badge>
            </CardHeader>
            <CardContent>
              {data.transactions.length === 0 ? (
                <p className="text-xs text-muted-foreground">暂无匹配到此订单的站内入账流水。</p>
              ) : (
                <div className="space-y-3">
                  {data.transactions.map((tx) => {
                    const key = `${tx.provider}-${tx.event_id}`;
                    const open = !!expandedTx[key];
                    return (
                      <div
                        key={key}
                        className="rounded-xl border border-border bg-muted/35 p-3.5 text-xs"
                      >
                        <div className="flex flex-wrap items-start justify-between gap-2">
                          <div className="min-w-0">
                            <div className="flex flex-wrap items-center gap-2">
                              <span className="font-semibold text-foreground">
                                {tx.provider_label}
                              </span>
                              <Badge variant={tx.state === "confirmed" ? "success" : "warning"}>
                                {tx.state_label}
                              </Badge>
                              {tx.claimed && <Badge variant="info">已核销绑定</Badge>}
                            </div>
                            <div className="mt-1 font-mono-num text-[11px] text-muted-foreground break-all">
                              事件：{tx.event_id}
                            </div>
                            {tx.reference && (
                              <div className="mt-0.5 font-mono-num text-[11px] text-muted-foreground break-all">
                                参考号：{tx.reference}
                              </div>
                            )}
                          </div>
                          <div className="text-right">
                            <div className="font-mono-num text-sm font-bold text-foreground">
                              {tx.amount_uncertain ? "金额待核对" : `${tx.amount} ${tx.currency}`}
                            </div>
                            <div className="mt-0.5 font-mono-num text-[11px] text-muted-foreground">
                              {tx.occurred_at}
                            </div>
                          </div>
                        </div>

                        {tx.reason_label && (
                          <div className="mt-2 rounded-lg bg-[#fff7e6] px-2.5 py-1.5 text-[11px] text-[#7c4700] dark:bg-amber-500/12 dark:text-amber-300">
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
                              className="inline-flex items-center gap-1 text-[11px] font-medium text-muted-foreground hover:text-foreground cursor-pointer"
                            >
                              {open ? (
                                <ChevronUp className="h-3.5 w-3.5" />
                              ) : (
                                <ChevronDown className="h-3.5 w-3.5" />
                              )}
                              <span>{open ? "收起原始字段" : "展开原始金额/资产明细"}</span>
                            </button>
                            {open && (
                              <pre className="mt-2 overflow-x-auto rounded-lg bg-[#0a101f] p-2.5 font-mono-num text-[11px] text-slate-200">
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
            <CardHeader className="flex-row items-center justify-between space-y-0 pb-3">
              <CardTitle>商户回调与投递日志</CardTitle>
              <Badge variant="secondary">{data.logs.length} 次尝试</Badge>
            </CardHeader>
            <CardContent>
              {data.callbacks.length > 0 && (
                <div className="space-y-2">
                  {data.callbacks.map((cb, idx) => (
                    <div
                      key={idx}
                      className="flex flex-wrap items-center justify-between gap-2 rounded-lg border border-border bg-muted/40 px-3.5 py-2.5 text-xs"
                    >
                      <div className="flex items-center gap-2">
                        <Badge
                          variant={
                            cb.delivered
                              ? "success"
                              : cb.state === "exhausted"
                                ? "destructive"
                                : "warning"
                          }
                        >
                          {cb.delivered ? "已确认送达" : cb.state_label}
                        </Badge>
                        <span className="font-mono-num text-muted-foreground">
                          已尝试 {cb.attempts} 次
                        </span>
                      </div>
                      <div className="font-mono-num text-[11px] text-muted-foreground">
                        {cb.delivered
                          ? `送达：${cb.delivered_at}`
                          : cb.next_at
                            ? `下次重试：${cb.next_at}`
                            : "等待调度"}
                      </div>
                      {cb.last_error_label && !cb.delivered && (
                        <div className="w-full text-[11px] text-destructive">
                          最近失败：{cb.last_error_label}
                        </div>
                      )}
                    </div>
                  ))}
                </div>
              )}

              {data.logs.length > 0 ? (
                <div className="mt-3.5 space-y-1.5 border-t border-border pt-3.5">
                  {data.logs.map((l, idx) => (
                    <div
                      key={idx}
                      className="flex items-start justify-between gap-3 rounded-lg px-2 py-1.5 text-xs hover:bg-muted/40"
                    >
                      <div className="flex min-w-0 items-start gap-2">
                        {l.success ? (
                          <CheckCircle2 className="mt-0.5 h-3.5 w-3.5 shrink-0 text-[#00b894]" />
                        ) : (
                          <XCircle className="mt-0.5 h-3.5 w-3.5 shrink-0 text-destructive" />
                        )}
                        <div className="min-w-0">
                          <span className="font-medium text-foreground">
                            第 {l.attempt} 次投递 · HTTP {l.status_code || "—"}
                          </span>
                          {l.error_label && (
                            <div className="mt-0.5 text-[11px] text-destructive break-words">
                              {l.error_label}
                            </div>
                          )}
                        </div>
                      </div>
                      <span className="shrink-0 font-mono-num text-[11px] text-muted-foreground">
                        {l.created_at}
                      </span>
                    </div>
                  ))}
                </div>
              ) : (
                data.callbacks.length === 0 && (
                  <p className="text-xs text-muted-foreground">
                    订单核销后将自动向商城 notify_url 发送回调通知。
                  </p>
                )
              )}
            </CardContent>
          </Card>

          {(data.historical_scans.length > 0 ||
            data.payment_recoveries.length > 0 ||
            data.recoveries.length > 0 ||
            data.cancellation_review_audits.length > 0) && (
            <Card>
              <CardHeader className="pb-3">
                <CardTitle>运维与审计记录</CardTitle>
              </CardHeader>
              <CardContent className="space-y-4">
                {data.historical_scans.length > 0 && (
                  <div>
                    <div className="mb-2 text-[11px] font-semibold text-muted-foreground uppercase">
                      历史补查任务
                    </div>
                    <div className="space-y-1.5 text-xs">
                      {data.historical_scans.map((hs, idx) => (
                        <div
                          key={idx}
                          className="flex flex-wrap items-center justify-between gap-2 rounded-lg bg-muted/50 px-3 py-2"
                        >
                          <div className="flex items-center gap-2">
                            <Badge variant={hs.state === "completed" ? "success" : "info"}>
                              {hs.state_label}
                            </Badge>
                            <span className="font-medium">{hs.provider_label}</span>
                            <span className="text-muted-foreground">
                              {hs.automatic ? "自动触发" : `操作人：${hs.operator}`}
                            </span>
                          </div>
                          <span className="font-mono-num text-[11px] text-muted-foreground">
                            水位 {hs.cursor}
                          </span>
                          {hs.last_error && (
                            <div className="w-full text-[11px] text-destructive">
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
                    <div className="mb-2 text-[11px] font-semibold text-muted-foreground uppercase">
                      人工补单记录
                    </div>
                    <div className="space-y-1.5 text-xs">
                      {data.payment_recoveries.map((pr, idx) => (
                        <div key={idx} className="rounded-lg bg-muted/50 px-3 py-2">
                          <div className="flex items-center justify-between">
                            <span className="font-medium">
                              {pr.provider_label} · {pr.event_id}
                            </span>
                            <span className="font-mono-num text-[11px] text-muted-foreground">
                              {pr.created_at}
                            </span>
                          </div>
                          <div className="mt-0.5 text-[11px] text-muted-foreground">
                            操作人：{pr.operator} {pr.reason ? `· 备注：${pr.reason}` : ""}
                          </div>
                        </div>
                      ))}
                    </div>
                  </div>
                )}

                {data.recoveries.length > 0 && (
                  <div>
                    <div className="mb-2 text-[11px] font-semibold text-muted-foreground uppercase">
                      手动重发回调记录
                    </div>
                    <div className="space-y-1.5 text-xs">
                      {data.recoveries.map((r, idx) => (
                        <div
                          key={idx}
                          className="flex items-center justify-between rounded-lg bg-muted/50 px-3 py-2"
                        >
                          <span>
                            {r.operator} 重置通知（原尝试 {r.previous_attempts} 次）
                            {r.reason ? ` · ${r.reason}` : ""}
                          </span>
                          <span className="font-mono-num text-[11px] text-muted-foreground">
                            {r.created_at}
                          </span>
                        </div>
                      ))}
                    </div>
                  </div>
                )}

                {data.cancellation_review_audits.length > 0 && (
                  <div>
                    <div className="mb-2 text-[11px] font-semibold text-muted-foreground uppercase">
                      退款凭证登记记录
                    </div>
                    <div className="space-y-1.5 text-xs">
                      {data.cancellation_review_audits.map((ra, idx) => (
                        <div key={idx} className="rounded-lg bg-muted/50 px-3 py-2">
                          <div className="flex items-center justify-between">
                            <span className="font-mono-num font-semibold text-[#0b7a5a] dark:text-[#4ef0d4]">
                              凭证：{ra.refund_reference}
                            </span>
                            <span className="font-mono-num text-[11px] text-muted-foreground">
                              {ra.created_at}
                            </span>
                          </div>
                          <div className="mt-0.5 text-[11px] text-muted-foreground">
                            操作人：{ra.operator} {ra.reason ? `· ${ra.reason}` : ""}
                          </div>
                        </div>
                      ))}
                    </div>
                  </div>
                )}
              </CardContent>
            </Card>
          )}
        </div>

        {/* Right Column: Contextual Operator Actions (5 cols) */}
        <div className="space-y-4 xl:col-span-5">
          {data.cancellation_reviews.length > 0 && (
            <Card className="border-[#f5a623]/40">
              <CardHeader className="pb-3">
                <div className="flex items-center gap-2 text-[#9a5b00] dark:text-amber-300">
                  <ShieldAlert className="h-4 w-4" />
                  <CardTitle>已取消订单入账退款登记</CardTitle>
                </div>
              </CardHeader>
              <CardContent className="space-y-3">
                {data.cancellation_reviews.map((rv) => {
                  const key = `${rv.provider}-${rv.event_id}`;
                  const form = refundInputs[key] || { reference: "", reason: "" };
                  const resolved = rv.state === "resolved";
                  return (
                    <div
                      key={rv.id}
                      className="rounded-xl border border-border bg-muted/40 p-3.5 text-xs"
                    >
                      <div className="flex items-center justify-between gap-2">
                        <span className="font-semibold text-foreground">
                          {rv.provider_label} · {rv.amount} {rv.currency}
                        </span>
                        <Badge variant={resolved ? "success" : "warning"}>
                          {resolved ? "已登记退款" : rv.evidence_state_label}
                        </Badge>
                      </div>
                      <div className="mt-1 font-mono-num text-[11px] text-muted-foreground break-all">
                        事件：{rv.event_id}
                      </div>
                      {resolved ? (
                        <div className="mt-2 rounded-lg bg-[#e6faf5] px-2.5 py-1.5 text-[11px] text-[#0b7a5a] dark:bg-[#00d4b6]/12 dark:text-[#4ef0d4]">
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
                            className="h-8 text-xs"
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
                            className="h-8 text-xs"
                          />
                          <Button
                            size="sm"
                            className="w-full"
                            loading={busyAction === `refund-${rv.id}`}
                            onClick={() => {
                              if (!form.reference.trim()) {
                                toast.warning("请填写外部退款凭证号");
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
              </CardContent>
            </Card>
          )}

          {canRetryNotify && (
            <Card>
              <CardHeader className="pb-3">
                <div className="flex items-center gap-2">
                  <BellRing className="h-4 w-4 text-primary" />
                  <CardTitle>重发商户回调</CardTitle>
                </div>
                <CardDescription>
                  若商城因网络波动未能确认到账，可立即重新安排投递（原商户单号不变）。
                </CardDescription>
              </CardHeader>
              <CardContent className="space-y-2.5">
                <Input
                  placeholder="重发备注（选填，记入审计日志）"
                  value={retryReason}
                  onChange={(e) => setRetryReason(e.target.value)}
                  className="h-8 text-xs"
                />
                <Button
                  size="sm"
                  className="w-full"
                  loading={busyAction === "retry"}
                  onClick={() =>
                    runPost("retry", `${baseURL}/retry-notify`, { reason: retryReason.trim() })
                  }
                >
                  <RotateCcw className="h-3.5 w-3.5" />
                  <span>立即重发回调</span>
                </Button>
              </CardContent>
            </Card>
          )}

          {canRescan && (
            <Card>
              <CardHeader className="pb-3">
                <div className="flex items-center gap-2">
                  <History className="h-4 w-4 text-[#0073e6] dark:text-sky-400" />
                  <CardTitle>历史到账补查</CardTitle>
                </div>
                <CardDescription>
                  若买家已付款但错过轮询窗口，可提交历史窗口补扫任务拉取该时段流水。
                </CardDescription>
              </CardHeader>
              <CardContent className="space-y-2.5">
                <Input
                  placeholder="补查原因（选填）"
                  value={rescanReason}
                  onChange={(e) => setRescanReason(e.target.value)}
                  className="h-8 text-xs"
                />
                <Button
                  variant="outline"
                  size="sm"
                  className="w-full"
                  loading={busyAction === "rescan"}
                  onClick={() =>
                    runPost("rescan", `${baseURL}/rescan`, { reason: rescanReason.trim() })
                  }
                >
                  <FileSearch className="h-3.5 w-3.5" />
                  <span>提交历史补查</span>
                </Button>
              </CardContent>
            </Card>
          )}

          {canReconcile && (
            <Card>
              <CardHeader className="pb-3">
                <div className="flex items-center gap-2">
                  <Wrench className="h-4 w-4 text-[#d97706] dark:text-amber-400" />
                  <CardTitle>按已验证流水补单</CardTitle>
                </div>
                <CardDescription>
                  当过期订单或异常入账已核验属实时，可手动关联资金事件编号并核销。
                </CardDescription>
              </CardHeader>
              <CardContent className="space-y-3">
                <div className="space-y-1.5">
                  <Label>收款平台</Label>
                  <Select value={recProvider} onValueChange={setRecProvider}>
                    <SelectTrigger className="h-9 text-xs">
                      <SelectValue placeholder="选择收款平台" />
                    </SelectTrigger>
                    <SelectContent>
                      {data.providers.map((p) => (
                        <SelectItem key={p.key} value={p.key}>
                          {p.name}
                        </SelectItem>
                      ))}
                    </SelectContent>
                  </Select>
                </div>
                <Input
                  placeholder="资金事件编号 (Event ID)"
                  value={recEventId}
                  onChange={(e) => setRecEventId(e.target.value)}
                  className="h-8 font-mono-num text-xs"
                />
                <Input
                  placeholder="补单核验说明（建议填写）"
                  value={recReason}
                  onChange={(e) => setRecReason(e.target.value)}
                  className="h-8 text-xs"
                />
                <Button
                  variant="secondary"
                  size="sm"
                  className="w-full"
                  loading={busyAction === "reconcile"}
                  onClick={() => {
                    if (!recEventId.trim()) {
                      toast.warning("请填写资金事件编号 (Event ID)");
                      return;
                    }
                    setConfirmState({
                      title: "确认执行人工补单？",
                      description: `将把 ${recProvider.toUpperCase()} 流水 ${recEventId.trim()} 关联到订单 ${order.out_trade_no} 并标记为已核销，随后发送付款成功回调。`,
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
              </CardContent>
            </Card>
          )}

          {canClose && (
            <Card className="border-destructive/30">
              <CardHeader className="pb-3">
                <div className="flex items-center gap-2 text-destructive">
                  <XCircle className="h-4 w-4" />
                  <CardTitle className="text-destructive">危险操作 · 关闭订单</CardTitle>
                </div>
                <CardDescription>
                  关闭后立即释放尾差槽位，后续站内入账不会再自动核销。
                </CardDescription>
              </CardHeader>
              <CardContent>
                <Button
                  variant="destructive"
                  size="sm"
                  className="w-full"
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
              </CardContent>
            </Card>
          )}

          {data.confirmations.length > 0 && (
            <Card>
              <CardHeader className="flex-row items-center gap-2 space-y-0 pb-3">
                <Clock className="h-4 w-4 text-muted-foreground" />
                <CardTitle>入账确认观察窗</CardTitle>
              </CardHeader>
              <CardContent className="space-y-2 text-xs">
                {data.confirmations.map((cf, i) => (
                  <div
                    key={i}
                    className="flex items-center justify-between rounded-lg bg-muted/50 px-3 py-2"
                  >
                    <Badge variant={cf.state === "confirmed" ? "success" : "warning"}>
                      {cf.state_label}
                    </Badge>
                    <span className="font-mono-num text-[11px] text-muted-foreground">
                      截止 {cf.deadline}
                    </span>
                  </div>
                ))}
              </CardContent>
            </Card>
          )}
        </div>
      </div>

      <Separator className="hidden" />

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
