import React, { useState } from "react";
import {
  AlertTriangle,
  ArrowRight,
  BellRing,
  CheckCircle2,
  Clock,
  ExternalLink,
  Gauge,
  History,
  Radio,
  RefreshCw,
  Settings2,
  ShieldAlert,
  Wallet,
} from "lucide-react";
import type { DashboardData } from "../lib/types";
import { Badge, Button, Card, OrderStatusBadge, cn } from "../components/ui";

function formatDuration(sec: number): string {
  if (!sec || sec <= 0) return "0 秒";
  if (sec < 60) return `${sec} 秒`;
  const m = Math.floor(sec / 60);
  if (m < 60) return `${m} 分钟`;
  const h = Math.floor(m / 60);
  return `${h} 小时 ${m % 60} 分`;
}

export function AdminDashboard({
  data,
  adminPath,
  onNavigate,
  onRefresh,
}: {
  data: DashboardData;
  adminPath: string;
  onNavigate: (url: string) => void;
  onRefresh: () => void;
}) {
  const [ledgerTab, setLedgerTab] = useState<"evidence" | "callbacks" | "reviews">("evidence");
  const [refreshing, setRefreshing] = useState(false);

  const handleLink = (e: React.MouseEvent<HTMLAnchorElement>, href: string) => {
    if (e.metaKey || e.ctrlKey || e.shiftKey || e.altKey || e.button !== 0) return;
    e.preventDefault();
    onNavigate(href);
  };

  const handleRefresh = () => {
    setRefreshing(true);
    onRefresh();
    setTimeout(() => setRefreshing(false), 600);
  };

  const pendingCallbacks = data.queues.callback_waiting + data.queues.callback_in_flight;
  const totalReviewAttention =
    data.queues.cancellation_review_waiting +
    data.queues.final_review_waiting +
    data.merchant_review_callbacks +
    data.review_confirmations;

  return (
    <div className="space-y-6">
      {/* Header */}
      <div className="flex flex-wrap items-center justify-between gap-4">
        <div>
          <h1 className="text-2xl font-bold tracking-tight text-slate-900 dark:text-white">
            收款概览
          </h1>
          <p className="mt-1 text-sm text-slate-500 dark:text-slate-400">
            实时监控交易所站内通道状态、到账轮询与商城回调投递
          </p>
        </div>
        <div className="flex items-center gap-2.5">
          <Button variant="outline" size="sm" onClick={handleRefresh}>
            <RefreshCw className={cn("h-3.5 w-3.5", refreshing && "animate-spin")} />
            <span>刷新数据</span>
          </Button>
          <Button
            variant="primary"
            size="sm"
            onClick={() => onNavigate(`${adminPath}/settings`)}
          >
            <Settings2 className="h-3.5 w-3.5" />
            <span>配置收款通道</span>
          </Button>
        </div>
      </div>

      {/* Operational Alert Banners */}
      {(data.cancel_warning ||
        data.exhausted_callbacks > 0 ||
        data.queues.cancellation_review_waiting > 0 ||
        data.active_channels === 0) && (
        <div className="space-y-2.5">
          {data.active_channels === 0 && (
            <div className="flex flex-wrap items-center justify-between gap-3 rounded-2xl border border-amber-200 bg-amber-50/90 px-4 py-3.5 text-sm text-amber-900 dark:border-amber-500/25 dark:bg-amber-500/10 dark:text-amber-200">
              <div className="flex items-center gap-2.5">
                <Wallet className="h-4 w-4 shrink-0 text-amber-600 dark:text-amber-400" />
                <span>尚未启用任何收款平台，买家打开收银台时将无法创建付款指令。</span>
              </div>
              <Button
                variant="outline"
                size="xs"
                onClick={() => onNavigate(`${adminPath}/settings`)}
              >
                立即配置
              </Button>
            </div>
          )}
          {data.cancel_warning && (
            <div className="flex items-start gap-2.5 rounded-2xl border border-rose-200 bg-rose-50/90 px-4 py-3.5 text-sm text-rose-800 dark:border-rose-500/25 dark:bg-rose-500/10 dark:text-rose-200">
              <ShieldAlert className="mt-0.5 h-4 w-4 shrink-0 text-rose-600 dark:text-rose-400" />
              <div className="leading-relaxed">
                <strong>取消订单同步异常：</strong>
                失败 {data.cancel_health.failures} · 缺失 {data.cancel_health.missing} · 冲突{" "}
                {data.cancel_health.conflicts} · 待发现 {data.cancel_health.discovery_pending}
                {data.cancel_health.last_success
                  ? `（最近成功：${data.cancel_health.last_success}）`
                  : "（尚未收到同步心跳）"}
              </div>
            </div>
          )}
          {data.exhausted_callbacks > 0 && (
            <div className="flex flex-wrap items-center justify-between gap-3 rounded-2xl border border-rose-200 bg-rose-50/90 px-4 py-3.5 text-sm text-rose-800 dark:border-rose-500/25 dark:bg-rose-500/10 dark:text-rose-200">
              <div className="flex items-center gap-2.5">
                <BellRing className="h-4 w-4 shrink-0 text-rose-600 dark:text-rose-400" />
                <span>
                  有 <strong>{data.exhausted_callbacks}</strong> 笔已核销订单的商户回调已达重试上限，请及时检查商城服务并手动重发。
                </span>
              </div>
              <Button
                variant="outline"
                size="xs"
                onClick={() => setLedgerTab("callbacks")}
              >
                查看队列
              </Button>
            </div>
          )}
          {data.queues.cancellation_review_waiting > 0 && (
            <div className="flex flex-wrap items-center justify-between gap-3 rounded-2xl border border-amber-200 bg-amber-50/90 px-4 py-3.5 text-sm text-amber-900 dark:border-amber-500/25 dark:bg-amber-500/10 dark:text-amber-200">
              <div className="flex items-center gap-2.5">
                <AlertTriangle className="h-4 w-4 shrink-0 text-amber-600 dark:text-amber-400" />
                <span>
                  有 <strong>{data.queues.cancellation_review_waiting}</strong> 笔已取消订单检测到买家入账，需人工核对并登记退款凭证。
                </span>
              </div>
              <Button
                variant="outline"
                size="xs"
                onClick={() => onNavigate(`${adminPath}/orders?status=CANCELED`)}
              >
                前往处理
              </Button>
            </div>
          )}
        </div>
      )}

      {/* 4-Column KPI Grid */}
      <div className="grid grid-cols-1 gap-4 sm:grid-cols-2 xl:grid-cols-4">
        <Card className="p-5">
          <div className="flex items-center justify-between">
            <span className="text-xs font-semibold tracking-wide text-slate-500 uppercase dark:text-slate-400">
              就绪收款通道
            </span>
            <span className="flex h-8 w-8 items-center justify-center rounded-lg bg-emerald-50 text-emerald-600 dark:bg-emerald-500/12 dark:text-emerald-400">
              <Radio className="h-4 w-4" />
            </span>
          </div>
          <div className="mt-3 flex items-baseline gap-2">
            <span className="font-mono-num text-3xl font-bold text-slate-900 dark:text-white">
              {data.ready_channels}
            </span>
            <span className="text-sm text-slate-400">/ {data.active_channels} 已启用</span>
          </div>
          <p className="mt-2 text-xs text-slate-500 dark:text-slate-400">
            {data.ready_channels > 0 ? "站内转账轮询运行中" : "暂无可用收款通道"}
          </p>
        </Card>

        <Card className="p-5">
          <div className="flex items-center justify-between">
            <span className="text-xs font-semibold tracking-wide text-slate-500 uppercase dark:text-slate-400">
              待确认回调
            </span>
            <span
              className={cn(
                "flex h-8 w-8 items-center justify-center rounded-lg",
                pendingCallbacks > 0 || data.exhausted_callbacks > 0
                  ? "bg-amber-50 text-amber-600 dark:bg-amber-500/12 dark:text-amber-400"
                  : "bg-slate-100 text-slate-500 dark:bg-white/8 dark:text-slate-400"
              )}
            >
              <BellRing className="h-4 w-4" />
            </span>
          </div>
          <div className="mt-3 flex items-baseline gap-2">
            <span className="font-mono-num text-3xl font-bold text-slate-900 dark:text-white">
              {pendingCallbacks}
            </span>
            {data.exhausted_callbacks > 0 && (
              <Badge tone="danger">{data.exhausted_callbacks} 达上限</Badge>
            )}
          </div>
          <p className="mt-2 text-xs text-slate-500 dark:text-slate-400">
            {data.queues.oldest_callback_seconds > 0
              ? `最早等待 ${formatDuration(data.queues.oldest_callback_seconds)}`
              : "商户通知全部畅通"}
          </p>
        </Card>

        <Card className="p-5">
          <div className="flex items-center justify-between">
            <span className="text-xs font-semibold tracking-wide text-slate-500 uppercase dark:text-slate-400">
              历史补查队列
            </span>
            <span className="flex h-8 w-8 items-center justify-center rounded-lg bg-sky-50 text-sky-600 dark:bg-sky-500/12 dark:text-sky-400">
              <History className="h-4 w-4" />
            </span>
          </div>
          <div className="mt-3 flex items-baseline gap-2">
            <span className="font-mono-num text-3xl font-bold text-slate-900 dark:text-white">
              {data.queues.historical_pending}
            </span>
            <span className="text-xs text-slate-400">项任务</span>
          </div>
          <p className="mt-2 text-xs text-slate-500 dark:text-slate-400">
            {data.queues.historical_pending > 0
              ? `剩余窗口 ${formatDuration(data.queues.historical_remaining_seconds)}`
              : "无积压补扫任务"}
          </p>
        </Card>

        <Card className="p-5">
          <div className="flex items-center justify-between">
            <span className="text-xs font-semibold tracking-wide text-slate-500 uppercase dark:text-slate-400">
              待人工复核
            </span>
            <span
              className={cn(
                "flex h-8 w-8 items-center justify-center rounded-lg",
                totalReviewAttention > 0
                  ? "bg-rose-50 text-rose-600 dark:bg-rose-500/12 dark:text-rose-400"
                  : "bg-emerald-50 text-emerald-600 dark:bg-emerald-500/12 dark:text-emerald-400"
              )}
            >
              {totalReviewAttention > 0 ? (
                <AlertTriangle className="h-4 w-4" />
              ) : (
                <CheckCircle2 className="h-4 w-4" />
              )}
            </span>
          </div>
          <div className="mt-3 flex items-baseline gap-2">
            <span className="font-mono-num text-3xl font-bold text-slate-900 dark:text-white">
              {totalReviewAttention}
            </span>
            <span className="text-xs text-slate-400">项待核对</span>
          </div>
          <p className="mt-2 text-xs text-slate-500 dark:text-slate-400">
            退款复核 {data.queues.cancellation_review_waiting} · 结算复核{" "}
            {data.review_confirmations}
          </p>
        </Card>
      </div>

      {/* 4-Column Exchange Channel Health Cards */}
      <section>
        <div className="mb-3 flex items-center justify-between">
          <h2 className="text-sm font-semibold text-slate-800 dark:text-slate-100">
            交易所通道健康度
          </h2>
          <a
            href={`${adminPath}/settings`}
            onClick={(e) => handleLink(e, `${adminPath}/settings`)}
            className="inline-flex items-center gap-1 text-xs font-medium text-emerald-600 hover:text-emerald-700 dark:text-emerald-400 dark:hover:text-emerald-300"
          >
            管理通道密钥
            <ArrowRight className="h-3 w-3" />
          </a>
        </div>
        <div className="grid grid-cols-1 gap-3.5 sm:grid-cols-2 xl:grid-cols-4">
          {data.channels.map((ch) => {
            const isOKX = ch.key === "okx";
            return (
              <Card
                key={ch.key}
                className={cn(
                  "group relative overflow-hidden p-4 transition-all hover:border-slate-300 dark:hover:border-white/16",
                  ch.ready && "ring-1 ring-emerald-500/15"
                )}
              >
                <div className="flex items-start justify-between gap-2">
                  <div className="flex items-center gap-2.5">
                    <div className="flex h-9 w-9 shrink-0 items-center justify-center rounded-xl bg-slate-100/90 p-1.5 dark:bg-white/8">
                      <img
                        src={ch.logo}
                        alt={ch.name}
                        className={cn("h-6 w-6 object-contain", isOKX && "brand-invert-dark")}
                      />
                    </div>
                    <div>
                      <div className="text-sm font-semibold text-slate-900 dark:text-white">
                        {ch.display_name}
                      </div>
                      <div className="mt-0.5 text-[11px] text-slate-400 uppercase">{ch.key}</div>
                    </div>
                  </div>
                  {ch.ready ? (
                    <Badge tone="emerald" dot pulse>
                      在线
                    </Badge>
                  ) : ch.configured ? (
                    <Badge tone="amber" dot>
                      待核验
                    </Badge>
                  ) : (
                    <Badge tone="neutral">未启用</Badge>
                  )}
                </div>

                <div className="mt-3.5 space-y-1.5 border-t border-slate-100 pt-3 text-xs dark:border-white/6">
                  {ch.has_scan ? (
                    <>
                      <div className="flex items-center justify-between text-slate-500 dark:text-slate-400">
                        <span>最近轮询</span>
                        <span className="font-mono-num text-slate-700 dark:text-slate-200">
                          {ch.last_success || "—"}
                        </span>
                      </div>
                      <div className="flex items-center justify-between text-slate-500 dark:text-slate-400">
                        <span>扫描水位</span>
                        <span className="font-mono-num text-slate-700 dark:text-slate-200">
                          {ch.scanned_until || "—"}
                        </span>
                      </div>
                    </>
                  ) : (
                    <div className="text-slate-400 dark:text-slate-500">
                      {ch.reason || (ch.configured ? "等待首次轮询完成" : "在支付配置中填写 UID 与只读 API")}
                    </div>
                  )}
                  {(ch.last_error || ch.pending_error) && (
                    <div className="mt-1.5 rounded-lg bg-rose-50 px-2.5 py-1.5 text-[11px] leading-snug text-rose-700 break-words dark:bg-rose-500/12 dark:text-rose-300">
                      {ch.last_error || ch.pending_error}
                    </div>
                  )}
                </div>

                <a
                  href={`${adminPath}/settings?view=${ch.key}`}
                  onClick={(e) => handleLink(e, `${adminPath}/settings?view=${ch.key}`)}
                  className="mt-3 inline-flex items-center gap-1 text-xs font-medium text-slate-500 transition hover:text-emerald-600 dark:text-slate-400 dark:hover:text-emerald-400"
                >
                  配置此通道
                  <ExternalLink className="h-3 w-3" />
                </a>
              </Card>
            );
          })}
        </div>
      </section>

      {/* Main Split: Recent Orders + Operational Telemetry */}
      <div className="grid grid-cols-1 gap-6 xl:grid-cols-12">
        {/* Recent Orders Table (8 cols) */}
        <Card className="overflow-hidden xl:col-span-8">
          <div className="flex items-center justify-between border-b border-slate-100 px-5 py-4 dark:border-white/6">
            <div>
              <h2 className="text-sm font-semibold text-slate-900 dark:text-white">最新订单</h2>
              <p className="mt-0.5 text-xs text-slate-500 dark:text-slate-400">
                点击任意订单查看付款指令、链上/站内流水与回调日志
              </p>
            </div>
            <a
              href={`${adminPath}/orders`}
              onClick={(e) => handleLink(e, `${adminPath}/orders`)}
              className="inline-flex shrink-0 items-center gap-1 whitespace-nowrap rounded-lg px-2.5 py-1.5 text-xs font-medium text-emerald-600 transition hover:bg-emerald-50 dark:text-emerald-400 dark:hover:bg-emerald-500/10"
            >
              全部订单
              <ArrowRight className="h-3.5 w-3.5" />
            </a>
          </div>

          {data.orders.length === 0 ? (
            <div className="px-6 py-14 text-center text-sm text-slate-400 dark:text-slate-500">
              暂无订单记录。配置好收款通道并通过 BEpusdt API 下单后将自动显示在此。
            </div>
          ) : (
            <div className="overflow-x-auto">
              <table className="w-full text-left text-sm">
                <thead>
                  <tr className="border-b border-slate-100 bg-slate-50/70 text-[11px] font-semibold tracking-wider text-slate-500 uppercase dark:border-white/6 dark:bg-white/3 dark:text-slate-400">
                    <th className="px-5 py-3">订单号 / 商品</th>
                    <th className="px-3 py-3">渠道</th>
                    <th className="px-3 py-3 text-right">应付金额</th>
                    <th className="px-3 py-3">状态</th>
                    <th className="px-5 py-3 text-right">创建时间</th>
                  </tr>
                </thead>
                <tbody className="divide-y divide-slate-100 dark:divide-white/6">
                  {data.orders.map((o) => (
                    <tr
                      key={o.trade_no}
                      onClick={() =>
                        onNavigate(`${adminPath}/orders/${encodeURIComponent(o.trade_no)}`)
                      }
                      className="cursor-pointer transition-colors hover:bg-slate-50/90 dark:hover:bg-white/4"
                    >
                      <td className="px-5 py-3.5">
                        <div className="font-mono-num text-xs font-semibold text-slate-900 dark:text-slate-100">
                          {o.out_trade_no}
                        </div>
                        <div className="mt-0.5 max-w-[220px] truncate text-xs text-slate-500 dark:text-slate-400">
                          {o.name || o.trade_no}
                        </div>
                      </td>
                      <td className="px-3 py-3.5 whitespace-nowrap">
                        <span className="text-xs font-medium text-slate-700 dark:text-slate-300">
                          {o.provider_label || "未选择"}
                        </span>
                      </td>
                      <td className="px-3 py-3.5 text-right whitespace-nowrap">
                        {o.has_pay ? (
                          <div className="font-mono-num text-xs font-semibold text-slate-900 dark:text-white">
                            {o.pay_amount}{" "}
                            <span className="text-[11px] font-normal text-slate-400">
                              {o.currency}
                            </span>
                          </div>
                        ) : (
                          <div className="font-mono-num text-xs text-slate-500">
                            ${o.original}
                          </div>
                        )}
                      </td>
                      <td className="px-3 py-3.5 whitespace-nowrap">
                        <OrderStatusBadge status={o.status} />
                      </td>
                      <td className="px-5 py-3.5 text-right font-mono-num text-xs whitespace-nowrap text-slate-500 dark:text-slate-400">
                        {o.created_short}
                      </td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          )}
        </Card>

        {/* Sync & Telemetry Sidebar (4 cols) */}
        <div className="space-y-4 xl:col-span-4">
          {/* Cancellation Refund Queue */}
          <Card className="p-5">
            <div className="flex items-center justify-between">
              <h3 className="text-sm font-semibold text-slate-900 dark:text-white">
                已取消入账复核
              </h3>
              <Badge tone={data.cancellation_review_queue.length > 0 ? "amber" : "emerald"}>
                {data.cancellation_review_queue.length} 笔
              </Badge>
            </div>
            {data.cancellation_review_queue.length === 0 ? (
              <p className="mt-3 text-xs text-slate-500 dark:text-slate-400">
                当前没有待人工处理退款的已取消订单。
              </p>
            ) : (
              <div className="mt-3 space-y-2">
                {data.cancellation_review_queue.map((item) => (
                  <a
                    key={`${item.trade_no}-${item.event_id}`}
                    href={`${adminPath}/orders/${encodeURIComponent(item.trade_no)}`}
                    onClick={(e) =>
                      handleLink(e, `${adminPath}/orders/${encodeURIComponent(item.trade_no)}`)
                    }
                    className="flex items-center justify-between rounded-xl border border-amber-200/80 bg-amber-50/60 px-3 py-2.5 text-xs transition hover:bg-amber-50 dark:border-amber-500/20 dark:bg-amber-500/8 dark:hover:bg-amber-500/14"
                  >
                    <div className="min-w-0">
                      <div className="font-mono-num font-semibold text-slate-900 truncate dark:text-white">
                        {item.trade_no}
                      </div>
                      <div className="mt-0.5 text-[11px] text-slate-500 truncate dark:text-slate-400">
                        {item.provider_label} · {item.event_id}
                      </div>
                    </div>
                    <ArrowRight className="h-3.5 w-3.5 shrink-0 text-amber-600 dark:text-amber-400" />
                  </a>
                ))}
              </div>
            )}
          </Card>

          {/* Runtime Telemetry */}
          <Card className="p-5">
            <div className="flex items-center gap-2">
              <Gauge className="h-4 w-4 text-emerald-600 dark:text-emerald-400" />
              <h3 className="text-sm font-semibold text-slate-900 dark:text-white">运行遥测</h3>
            </div>
            <dl className="mt-3.5 space-y-2.5 text-xs">
              {data.binance_usage && (
                <>
                  <div className="flex items-center justify-between">
                    <dt className="text-slate-500 dark:text-slate-400">Binance 请求计数</dt>
                    <dd className="font-mono-num font-medium text-slate-800 dark:text-slate-200">
                      {data.binance_usage.requests}
                    </dd>
                  </div>
                  <div className="flex items-center justify-between">
                    <dt className="text-slate-500 dark:text-slate-400">Binance 分钟权重</dt>
                    <dd className="font-mono-num font-medium text-slate-800 dark:text-slate-200">
                      {data.binance_usage.minute_uid_weight}
                    </dd>
                  </div>
                </>
              )}
              <div className="flex items-center justify-between">
                <dt className="text-slate-500 dark:text-slate-400">取消同步心跳</dt>
                <dd className="font-mono-num font-medium text-slate-800 dark:text-slate-200">
                  {data.cancel_health.last_success || (data.cancel_required ? "未上报" : "未启用")}
                </dd>
              </div>
              <div className="flex items-center justify-between">
                <dt className="text-slate-500 dark:text-slate-400">结算确认待核对</dt>
                <dd className="font-mono-num font-medium text-slate-800 dark:text-slate-200">
                  {data.queues.final_review_waiting}
                </dd>
              </div>
              <div className="flex items-center justify-between">
                <dt className="text-slate-500 dark:text-slate-400">商户人工核对回调</dt>
                <dd className="font-mono-num font-medium text-slate-800 dark:text-slate-200">
                  {data.merchant_review_callbacks}
                </dd>
              </div>
            </dl>

            {data.ton_checkpoints.length > 0 && (
              <div className="mt-4 border-t border-slate-100 pt-3 dark:border-white/6">
                <div className="text-[11px] font-semibold text-slate-500 dark:text-slate-400">
                  TON 检查点 ({data.ton_checkpoints.length})
                </div>
                <div className="mt-1.5 space-y-1">
                  {data.ton_checkpoints.slice(0, 3).map((cp, idx) => (
                    <div
                      key={idx}
                      className="flex items-center justify-between font-mono-num text-[11px] text-slate-500 dark:text-slate-400"
                    >
                      <span>LT {cp.lt}</span>
                      <span>{cp.pages} 页</span>
                    </div>
                  ))}
                </div>
              </div>
            )}
          </Card>
        </div>
      </div>

      {/* Bottom Tabbed Ledger */}
      <Card className="overflow-hidden">
        <div className="flex flex-wrap items-center justify-between gap-3 border-b border-slate-100 px-5 py-3.5 dark:border-white/6">
          <div className="flex max-w-full items-center gap-1 overflow-x-auto rounded-xl bg-slate-100/90 p-1 dark:bg-white/6">
            {[
              { key: "evidence", label: "未匹配流水", count: data.evidence.length },
              { key: "callbacks", label: "待确认通知", count: data.callbacks.length },
              { key: "reviews", label: "待人工复核", count: data.confirmation_reviews.length },
            ].map((tab) => {
              const active = ledgerTab === tab.key;
              return (
                <button
                  key={tab.key}
                  type="button"
                  onClick={() => setLedgerTab(tab.key as any)}
                  className={cn(
                    "inline-flex shrink-0 items-center gap-1.5 whitespace-nowrap rounded-lg px-3 py-1.5 text-xs font-semibold transition cursor-pointer",
                    active
                      ? "bg-white text-slate-900 shadow-2xs dark:bg-[#141c2c] dark:text-white"
                      : "text-slate-500 hover:text-slate-800 dark:text-slate-400 dark:hover:text-slate-200"
                  )}
                >
                  <span>{tab.label}</span>
                  <span
                    className={cn(
                      "rounded-full px-1.5 py-0.2 font-mono-num text-[10px]",
                      active
                        ? "bg-emerald-500/15 text-emerald-700 dark:text-emerald-300"
                        : "bg-slate-200/80 text-slate-600 dark:bg-white/10 dark:text-slate-400"
                    )}
                  >
                    {tab.count}
                  </span>
                </button>
              );
            })}
          </div>
          <span className="flex items-center gap-1.5 text-xs text-slate-400">
            <Clock className="h-3.5 w-3.5" />
            <span>仅展示近期记录</span>
          </span>
        </div>

        {/* Tab 1: Unmatched / Evidence Transactions */}
        {ledgerTab === "evidence" && (
          <div className="overflow-x-auto">
            {data.evidence.length === 0 ? (
              <div className="px-6 py-10 text-center text-sm text-slate-400 dark:text-slate-500">
                暂无未匹配或异常的站内入账流水。
              </div>
            ) : (
              <table className="w-full text-left text-xs">
                <thead>
                  <tr className="border-b border-slate-100 bg-slate-50/60 text-[11px] font-semibold text-slate-500 uppercase dark:border-white/6 dark:bg-white/3 dark:text-slate-400">
                    <th className="px-5 py-2.5">平台 / 事件编号</th>
                    <th className="px-3 py-2.5">收款账号</th>
                    <th className="px-3 py-2.5 text-right">金额</th>
                    <th className="px-3 py-2.5">状态 / 原因</th>
                    <th className="px-5 py-2.5 text-right">到账时间</th>
                  </tr>
                </thead>
                <tbody className="divide-y divide-slate-100 dark:divide-white/6">
                  {data.evidence.map((tx) => (
                    <tr key={`${tx.provider}-${tx.event_id}`} className="hover:bg-slate-50/60 dark:hover:bg-white/3">
                      <td className="px-5 py-3">
                        <div className="font-semibold text-slate-800 dark:text-slate-200">
                          {tx.provider_label}
                        </div>
                        <div className="mt-0.5 font-mono-num text-[11px] text-slate-500 break-all">
                          {tx.event_id}
                        </div>
                      </td>
                      <td className="px-3 py-3 font-mono-num text-slate-600 dark:text-slate-300">
                        {tx.receiver || "—"}
                      </td>
                      <td className="px-3 py-3 text-right font-mono-num font-semibold text-slate-900 whitespace-nowrap dark:text-white">
                        {tx.amount_uncertain ? "待核对" : `${tx.amount} ${tx.currency}`}
                      </td>
                      <td className="px-3 py-3">
                        <Badge tone={tx.state === "confirmed" ? "emerald" : "amber"}>
                          {tx.state_label}
                        </Badge>
                        {tx.reason_label && (
                          <div className="mt-1 text-[11px] text-slate-500 dark:text-slate-400">
                            {tx.reason_label}
                          </div>
                        )}
                      </td>
                      <td className="px-5 py-3 text-right font-mono-num whitespace-nowrap text-slate-500 dark:text-slate-400">
                        {tx.occurred_at}
                      </td>
                    </tr>
                  ))}
                </tbody>
              </table>
            )}
          </div>
        )}

        {/* Tab 2: Pending Callbacks */}
        {ledgerTab === "callbacks" && (
          <div className="overflow-x-auto">
            {data.callbacks.length === 0 ? (
              <div className="px-6 py-10 text-center text-sm text-slate-400 dark:text-slate-500">
                当前所有商户回调均已成功送达。
              </div>
            ) : (
              <table className="w-full text-left text-xs">
                <thead>
                  <tr className="border-b border-slate-100 bg-slate-50/60 text-[11px] font-semibold text-slate-500 uppercase dark:border-white/6 dark:bg-white/3 dark:text-slate-400">
                    <th className="px-5 py-2.5">订单号</th>
                    <th className="px-3 py-2.5">状态</th>
                    <th className="px-3 py-2.5">已尝试</th>
                    <th className="px-3 py-2.5">最近错误</th>
                    <th className="px-5 py-2.5 text-right">下次重试</th>
                  </tr>
                </thead>
                <tbody className="divide-y divide-slate-100 dark:divide-white/6">
                  {data.callbacks.map((cb, idx) => (
                    <tr
                      key={cb.trade_no || idx}
                      onClick={() =>
                        cb.trade_no &&
                        onNavigate(`${adminPath}/orders/${encodeURIComponent(cb.trade_no)}`)
                      }
                      className="cursor-pointer hover:bg-slate-50/80 dark:hover:bg-white/4"
                    >
                      <td className="px-5 py-3 font-mono-num">
                        <div className="font-semibold text-slate-900 dark:text-white">
                          {cb.out_trade_no || cb.trade_no}
                        </div>
                        {cb.out_trade_no && cb.trade_no && (
                          <div className="text-[11px] text-slate-400">{cb.trade_no}</div>
                        )}
                      </td>
                      <td className="px-3 py-3">
                        <Badge tone={cb.state === "exhausted" ? "danger" : "amber"}>
                          {cb.state_label}
                        </Badge>
                      </td>
                      <td className="px-3 py-3 font-mono-num text-slate-600 dark:text-slate-300">
                        {cb.attempts} 次
                      </td>
                      <td className="px-3 py-3 max-w-xs truncate text-slate-500 dark:text-slate-400">
                        {cb.last_error_label || cb.last_error || "—"}
                      </td>
                      <td className="px-5 py-3 text-right font-mono-num whitespace-nowrap text-slate-500 dark:text-slate-400">
                        {cb.next_at || "—"}
                      </td>
                    </tr>
                  ))}
                </tbody>
              </table>
            )}
          </div>
        )}

        {/* Tab 3: Confirmation Reviews */}
        {ledgerTab === "reviews" && (
          <div className="overflow-x-auto">
            {data.confirmation_reviews.length === 0 ? (
              <div className="px-6 py-10 text-center text-sm text-slate-400 dark:text-slate-500">
                当前没有待人工核对的到账确认任务。
              </div>
            ) : (
              <table className="w-full text-left text-xs">
                <thead>
                  <tr className="border-b border-slate-100 bg-slate-50/60 text-[11px] font-semibold text-slate-500 uppercase dark:border-white/6 dark:bg-white/3 dark:text-slate-400">
                    <th className="px-5 py-2.5">收款平台</th>
                    <th className="px-3 py-2.5">资金事件编号</th>
                    <th className="px-5 py-2.5 text-right">核对截止时间</th>
                  </tr>
                </thead>
                <tbody className="divide-y divide-slate-100 dark:divide-white/6">
                  {data.confirmation_reviews.map((rv, idx) => (
                    <tr key={`${rv.provider}-${rv.event_id}-${idx}`}>
                      <td className="px-5 py-3 font-semibold text-slate-800 dark:text-slate-200">
                        {rv.provider_label}
                      </td>
                      <td className="px-3 py-3 font-mono-num text-slate-600 break-all dark:text-slate-300">
                        {rv.event_id}
                      </td>
                      <td className="px-5 py-3 text-right font-mono-num text-slate-500 dark:text-slate-400">
                        {rv.deadline}
                      </td>
                    </tr>
                  ))}
                </tbody>
              </table>
            )}
          </div>
        )}
      </Card>
    </div>
  );
}
