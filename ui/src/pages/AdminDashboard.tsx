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
import { cn } from "../lib/utils";
import { Badge } from "../components/ui/badge";
import { Button } from "../components/ui/button";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "../components/ui/card";
import { Separator } from "../components/ui/separator";
import { OrderStatusBadge } from "../components/ui/shared";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "../components/ui/table";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "../components/ui/tabs";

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
          <h1 className="text-2xl font-bold tracking-tight text-foreground">收款概览</h1>
          <p className="mt-1 text-sm text-muted-foreground">
            实时监控交易所站内通道状态、到账轮询水位与商城回调投递
          </p>
        </div>
        <div className="flex items-center gap-2">
          <Button variant="outline" size="sm" onClick={handleRefresh}>
            <RefreshCw className={cn("h-3.5 w-3.5", refreshing && "animate-spin")} />
            <span>刷新</span>
          </Button>
          <Button size="sm" onClick={() => onNavigate(`${adminPath}/settings`)}>
            <Settings2 className="h-3.5 w-3.5" />
            <span>配置通道</span>
          </Button>
        </div>
      </div>

      {/* Alert Banners */}
      {(data.cancel_warning ||
        data.exhausted_callbacks > 0 ||
        data.queues.cancellation_review_waiting > 0 ||
        data.active_channels === 0) && (
        <div className="space-y-2.5">
          {data.active_channels === 0 && (
            <div className="flex flex-wrap items-center justify-between gap-3 rounded-xl border border-[#f5a623]/35 bg-[#fff7e6] px-4 py-3 text-xs text-[#7c4700] dark:border-amber-500/25 dark:bg-amber-500/10 dark:text-amber-200">
              <div className="flex items-center gap-2.5">
                <Wallet className="h-4 w-4 shrink-0 text-[#d97706] dark:text-amber-400" />
                <span>尚未启用任何收款平台，买家打开收银台时将无法创建付款指令。</span>
              </div>
              <Button variant="outline" size="xs" onClick={() => onNavigate(`${adminPath}/settings`)}>
                立即配置
              </Button>
            </div>
          )}
          {data.cancel_warning && (
            <div className="flex items-start gap-2.5 rounded-xl border border-destructive/25 bg-[#fff0f3] px-4 py-3 text-xs text-[#c01034] dark:bg-rose-500/12 dark:text-rose-200">
              <ShieldAlert className="mt-0.5 h-4 w-4 shrink-0" />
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
            <div className="flex items-center gap-2.5 rounded-xl border border-destructive/25 bg-[#fff0f3] px-4 py-3 text-xs text-[#c01034] dark:bg-rose-500/12 dark:text-rose-200">
              <BellRing className="h-4 w-4 shrink-0" />
              <span>
                有 <strong>{data.exhausted_callbacks}</strong> 笔已核销订单的商户回调已达重试上限，请及时核查商城服务并手动重发。
              </span>
            </div>
          )}
          {data.queues.cancellation_review_waiting > 0 && (
            <div className="flex flex-wrap items-center justify-between gap-3 rounded-xl border border-[#f5a623]/35 bg-[#fff7e6] px-4 py-3 text-xs text-[#7c4700] dark:border-amber-500/25 dark:bg-amber-500/10 dark:text-amber-200">
              <div className="flex items-center gap-2.5">
                <AlertTriangle className="h-4 w-4 shrink-0 text-[#d97706] dark:text-amber-400" />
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

      {/* 4-Column KPI Row */}
      <div className="grid grid-cols-1 gap-4 sm:grid-cols-2 xl:grid-cols-4">
        <Card className="p-5">
          <div className="flex items-center justify-between">
            <span className="text-xs font-medium text-muted-foreground">就绪收款通道</span>
            <span className="flex h-8 w-8 items-center justify-center rounded-lg bg-accent text-primary">
              <Radio className="h-4 w-4" />
            </span>
          </div>
          <div className="mt-3 flex items-baseline gap-2">
            <span className="font-mono-num text-3xl font-bold tracking-tight text-foreground">
              {data.ready_channels}
            </span>
            <span className="text-xs text-muted-foreground">/ {data.active_channels} 已启用</span>
          </div>
          <p className="mt-1.5 text-xs text-muted-foreground">
            {data.ready_channels > 0 ? "站内转账轮询运行中" : "暂无可用收款通道"}
          </p>
        </Card>

        <Card className="p-5">
          <div className="flex items-center justify-between">
            <span className="text-xs font-medium text-muted-foreground">待确认回调</span>
            <span
              className={cn(
                "flex h-8 w-8 items-center justify-center rounded-lg",
                pendingCallbacks > 0 || data.exhausted_callbacks > 0
                  ? "bg-[#fff7e6] text-[#d97706] dark:bg-amber-500/15 dark:text-amber-400"
                  : "bg-secondary text-muted-foreground"
              )}
            >
              <BellRing className="h-4 w-4" />
            </span>
          </div>
          <div className="mt-3 flex items-baseline gap-2">
            <span className="font-mono-num text-3xl font-bold tracking-tight text-foreground">
              {pendingCallbacks}
            </span>
            {data.exhausted_callbacks > 0 && (
              <Badge variant="destructive">{data.exhausted_callbacks} 达上限</Badge>
            )}
          </div>
          <p className="mt-1.5 text-xs text-muted-foreground">
            {data.queues.oldest_callback_seconds > 0
              ? `最早等待 ${formatDuration(data.queues.oldest_callback_seconds)}`
              : "商户通知全部畅通"}
          </p>
        </Card>

        <Card className="p-5">
          <div className="flex items-center justify-between">
            <span className="text-xs font-medium text-muted-foreground">历史补查队列</span>
            <span className="flex h-8 w-8 items-center justify-center rounded-lg bg-[#ebf5ff] text-[#0073e6] dark:bg-sky-500/15 dark:text-sky-400">
              <History className="h-4 w-4" />
            </span>
          </div>
          <div className="mt-3 flex items-baseline gap-2">
            <span className="font-mono-num text-3xl font-bold tracking-tight text-foreground">
              {data.queues.historical_pending}
            </span>
            <span className="text-xs text-muted-foreground">项任务</span>
          </div>
          <p className="mt-1.5 text-xs text-muted-foreground">
            {data.queues.historical_pending > 0
              ? `剩余窗口 ${formatDuration(data.queues.historical_remaining_seconds)}`
              : "无积压补扫任务"}
          </p>
        </Card>

        <Card className="p-5">
          <div className="flex items-center justify-between">
            <span className="text-xs font-medium text-muted-foreground">待人工复核</span>
            <span
              className={cn(
                "flex h-8 w-8 items-center justify-center rounded-lg",
                totalReviewAttention > 0
                  ? "bg-[#fff0f3] text-[#df1b41] dark:bg-rose-500/15 dark:text-rose-400"
                  : "bg-[#e6faf5] text-[#0b7a5a] dark:bg-[#00d4b6]/15 dark:text-[#4ef0d4]"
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
            <span className="font-mono-num text-3xl font-bold tracking-tight text-foreground">
              {totalReviewAttention}
            </span>
            <span className="text-xs text-muted-foreground">项待核对</span>
          </div>
          <p className="mt-1.5 text-xs text-muted-foreground">
            退款复核 {data.queues.cancellation_review_waiting} · 结算复核{" "}
            {data.review_confirmations}
          </p>
        </Card>
      </div>

      {/* Exchange Channels */}
      <section>
        <div className="mb-3 flex items-center justify-between">
          <h2 className="text-sm font-semibold text-foreground">交易所通道健康度</h2>
          <a
            href={`${adminPath}/settings`}
            onClick={(e) => handleLink(e, `${adminPath}/settings`)}
            className="inline-flex shrink-0 items-center gap-1 whitespace-nowrap text-xs font-medium text-primary hover:underline"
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
                  "p-4 transition-colors hover:border-primary/40",
                  ch.ready && "border-[#00b894]/35"
                )}
              >
                <div className="flex items-start justify-between gap-2">
                  <div className="flex items-center gap-2.5">
                    <div className="flex h-9 w-9 shrink-0 items-center justify-center rounded-lg border border-border/80 bg-muted/60 p-1.5">
                      <img
                        src={ch.logo}
                        alt={ch.name}
                        className={cn("h-5 w-5 object-contain", isOKX && "brand-invert-dark")}
                      />
                    </div>
                    <div>
                      <div className="text-sm font-semibold text-foreground">{ch.display_name}</div>
                      <div className="text-[11px] text-muted-foreground uppercase">{ch.key}</div>
                    </div>
                  </div>
                  {ch.ready ? (
                    <Badge variant="success" dot pulse>
                      在线
                    </Badge>
                  ) : ch.configured ? (
                    <Badge variant="warning" dot>
                      待核验
                    </Badge>
                  ) : (
                    <Badge variant="secondary">未启用</Badge>
                  )}
                </div>

                <Separator className="my-3" />

                <div className="space-y-1.5 text-xs">
                  {ch.has_scan ? (
                    <>
                      <div className="flex items-center justify-between text-muted-foreground">
                        <span>最近轮询</span>
                        <span className="font-mono-num text-foreground">
                          {ch.last_success || "—"}
                        </span>
                      </div>
                      <div className="flex items-center justify-between text-muted-foreground">
                        <span>扫描水位</span>
                        <span className="font-mono-num text-foreground">
                          {ch.scanned_until || "—"}
                        </span>
                      </div>
                    </>
                  ) : (
                    <div className="text-muted-foreground">
                      {ch.reason || (ch.configured ? "等待首次轮询完成" : "前往支付配置填写 UID 与只读密钥")}
                    </div>
                  )}
                  {(ch.last_error || ch.pending_error) && (
                    <div className="mt-1.5 rounded-lg bg-[#fff0f3] px-2.5 py-1.5 text-[11px] leading-snug text-[#c01034] break-words dark:bg-rose-500/12 dark:text-rose-300">
                      {ch.last_error || ch.pending_error}
                    </div>
                  )}
                </div>

                <a
                  href={`${adminPath}/settings?view=${ch.key}`}
                  onClick={(e) => handleLink(e, `${adminPath}/settings?view=${ch.key}`)}
                  className="mt-3 inline-flex items-center gap-1 text-xs font-medium text-muted-foreground transition hover:text-primary"
                >
                  配置此通道
                  <ExternalLink className="h-3 w-3" />
                </a>
              </Card>
            );
          })}
        </div>
      </section>

      {/* Main Split: Recent Orders + Telemetry */}
      <div className="grid grid-cols-1 gap-6 xl:grid-cols-12">
        <Card className="overflow-hidden xl:col-span-8">
          <div className="flex items-center justify-between gap-3 border-b border-border px-5 py-4">
            <div>
              <CardTitle>最新订单</CardTitle>
              <CardDescription className="mt-1">
                点击任意订单查看付款指令、关联流水与回调日志
              </CardDescription>
            </div>
            <Button variant="ghost" size="xs" asChild>
              <a
                href={`${adminPath}/orders`}
                onClick={(e) => handleLink(e, `${adminPath}/orders`)}
                className="shrink-0 whitespace-nowrap text-primary"
              >
                全部订单
                <ArrowRight className="h-3.5 w-3.5" />
              </a>
            </Button>
          </div>

          {data.orders.length === 0 ? (
            <div className="px-6 py-14 text-center text-sm text-muted-foreground">
              暂无订单记录。配置收款通道并通过 BEpusdt 下单后将自动显示。
            </div>
          ) : (
            <Table>
              <TableHeader>
                <TableRow className="hover:bg-transparent">
                  <TableHead className="pl-5">订单号 / 商品</TableHead>
                  <TableHead>渠道</TableHead>
                  <TableHead className="text-right">应付金额</TableHead>
                  <TableHead>状态</TableHead>
                  <TableHead className="pr-5 text-right">创建时间</TableHead>
                </TableRow>
              </TableHeader>
              <TableBody>
                {data.orders.map((o) => (
                  <TableRow
                    key={o.trade_no}
                    onClick={() =>
                      onNavigate(`${adminPath}/orders/${encodeURIComponent(o.trade_no)}`)
                    }
                    className="cursor-pointer"
                  >
                    <TableCell className="pl-5">
                      <div className="font-mono-num text-xs font-semibold text-foreground">
                        {o.out_trade_no}
                      </div>
                      <div className="mt-0.5 max-w-[220px] truncate text-xs text-muted-foreground">
                        {o.name || o.trade_no}
                      </div>
                    </TableCell>
                    <TableCell className="whitespace-nowrap text-xs font-medium text-foreground">
                      {o.provider_label || "未选择"}
                    </TableCell>
                    <TableCell className="text-right whitespace-nowrap">
                      {o.has_pay ? (
                        <span className="font-mono-num text-xs font-semibold text-foreground">
                          {o.pay_amount}{" "}
                          <span className="font-normal text-muted-foreground">{o.currency}</span>
                        </span>
                      ) : (
                        <span className="font-mono-num text-xs text-muted-foreground">
                          ${o.original}
                        </span>
                      )}
                    </TableCell>
                    <TableCell className="whitespace-nowrap">
                      <OrderStatusBadge status={o.status} />
                    </TableCell>
                    <TableCell className="pr-5 text-right font-mono-num text-xs whitespace-nowrap text-muted-foreground">
                      {o.created_short}
                    </TableCell>
                  </TableRow>
                ))}
              </TableBody>
            </Table>
          )}
        </Card>

        {/* Right Telemetry Stack */}
        <div className="space-y-4 xl:col-span-4">
          <Card>
            <CardHeader className="flex-row items-center justify-between space-y-0 pb-3">
              <CardTitle>已取消入账复核</CardTitle>
              <Badge variant={data.cancellation_review_queue.length > 0 ? "warning" : "success"}>
                {data.cancellation_review_queue.length} 笔
              </Badge>
            </CardHeader>
            <CardContent>
              {data.cancellation_review_queue.length === 0 ? (
                <p className="text-xs text-muted-foreground">
                  当前没有待人工登记退款的已取消订单。
                </p>
              ) : (
                <div className="space-y-2">
                  {data.cancellation_review_queue.map((item) => (
                    <a
                      key={`${item.trade_no}-${item.event_id}`}
                      href={`${adminPath}/orders/${encodeURIComponent(item.trade_no)}`}
                      onClick={(e) =>
                        handleLink(e, `${adminPath}/orders/${encodeURIComponent(item.trade_no)}`)
                      }
                      className="flex items-center justify-between rounded-lg border border-[#f5a623]/30 bg-[#fff7e6]/70 px-3 py-2 text-xs transition hover:bg-[#fff7e6] dark:bg-amber-500/10"
                    >
                      <div className="min-w-0">
                        <div className="truncate font-mono-num font-semibold text-foreground">
                          {item.trade_no}
                        </div>
                        <div className="mt-0.5 truncate text-[11px] text-muted-foreground">
                          {item.provider_label} · {item.event_id}
                        </div>
                      </div>
                      <ArrowRight className="h-3.5 w-3.5 shrink-0 text-[#d97706]" />
                    </a>
                  ))}
                </div>
              )}
            </CardContent>
          </Card>

          <Card>
            <CardHeader className="flex-row items-center gap-2 space-y-0 pb-3">
              <Gauge className="h-4 w-4 text-primary" />
              <CardTitle>运行遥测</CardTitle>
            </CardHeader>
            <CardContent>
              <dl className="space-y-2.5 text-xs">
                {data.binance_usage && (
                  <>
                    <div className="flex items-center justify-between">
                      <dt className="text-muted-foreground">Binance 请求计数</dt>
                      <dd className="font-mono-num font-semibold text-foreground">
                        {data.binance_usage.requests}
                      </dd>
                    </div>
                    <div className="flex items-center justify-between">
                      <dt className="text-muted-foreground">Binance 分钟权重</dt>
                      <dd className="font-mono-num font-semibold text-foreground">
                        {data.binance_usage.minute_uid_weight}
                      </dd>
                    </div>
                  </>
                )}
                <div className="flex items-center justify-between">
                  <dt className="text-muted-foreground">取消同步心跳</dt>
                  <dd className="font-mono-num font-semibold text-foreground">
                    {data.cancel_health.last_success || (data.cancel_required ? "未上报" : "未启用")}
                  </dd>
                </div>
                <div className="flex items-center justify-between">
                  <dt className="text-muted-foreground">结算确认待核对</dt>
                  <dd className="font-mono-num font-semibold text-foreground">
                    {data.queues.final_review_waiting}
                  </dd>
                </div>
                <div className="flex items-center justify-between">
                  <dt className="text-muted-foreground">商户人工核对回调</dt>
                  <dd className="font-mono-num font-semibold text-foreground">
                    {data.merchant_review_callbacks}
                  </dd>
                </div>
              </dl>

              {data.ton_checkpoints.length > 0 && (
                <>
                  <Separator className="my-3.5" />
                  <div className="text-[11px] font-semibold text-muted-foreground">
                    TON 检查点 ({data.ton_checkpoints.length})
                  </div>
                  <div className="mt-1.5 space-y-1">
                    {data.ton_checkpoints.slice(0, 3).map((cp, idx) => (
                      <div
                        key={idx}
                        className="flex items-center justify-between font-mono-num text-[11px] text-muted-foreground"
                      >
                        <span>LT {cp.lt}</span>
                        <span>{cp.pages} 页</span>
                      </div>
                    ))}
                  </div>
                </>
              )}
            </CardContent>
          </Card>
        </div>
      </div>

      {/* Bottom Ledger powered by Radix Tabs */}
      <Card className="overflow-hidden">
        <Tabs defaultValue="evidence" className="w-full">
          <div className="flex flex-wrap items-center justify-between gap-3 border-b border-border px-5 py-3.5">
            <TabsList className="max-w-full overflow-x-auto">
              <TabsTrigger value="evidence">
                <span>未匹配流水</span>
                <span className="rounded-full bg-primary/12 px-1.5 font-mono-num text-[10px] text-primary">
                  {data.evidence.length}
                </span>
              </TabsTrigger>
              <TabsTrigger value="callbacks">
                <span>待确认通知</span>
                <span className="rounded-full bg-primary/12 px-1.5 font-mono-num text-[10px] text-primary">
                  {data.callbacks.length}
                </span>
              </TabsTrigger>
              <TabsTrigger value="reviews">
                <span>待人工复核</span>
                <span className="rounded-full bg-primary/12 px-1.5 font-mono-num text-[10px] text-primary">
                  {data.confirmation_reviews.length}
                </span>
              </TabsTrigger>
            </TabsList>
            <span className="flex items-center gap-1.5 text-xs text-muted-foreground">
              <Clock className="h-3.5 w-3.5" />
              <span>近期记录</span>
            </span>
          </div>

          <TabsContent value="evidence" className="mt-0">
            {data.evidence.length === 0 ? (
              <div className="px-6 py-10 text-center text-sm text-muted-foreground">
                暂无未匹配或异常的站内入账流水。
              </div>
            ) : (
              <Table>
                <TableHeader>
                  <TableRow className="hover:bg-transparent">
                    <TableHead className="pl-5">平台 / 事件编号</TableHead>
                    <TableHead>收款账号</TableHead>
                    <TableHead className="text-right">金额</TableHead>
                    <TableHead>状态 / 原因</TableHead>
                    <TableHead className="pr-5 text-right">到账时间</TableHead>
                  </TableRow>
                </TableHeader>
                <TableBody>
                  {data.evidence.map((tx) => (
                    <TableRow key={`${tx.provider}-${tx.event_id}`}>
                      <TableCell className="pl-5 text-xs">
                        <div className="font-semibold text-foreground">{tx.provider_label}</div>
                        <div className="mt-0.5 font-mono-num text-[11px] text-muted-foreground break-all">
                          {tx.event_id}
                        </div>
                      </TableCell>
                      <TableCell className="font-mono-num text-xs text-muted-foreground">
                        {tx.receiver || "—"}
                      </TableCell>
                      <TableCell className="text-right font-mono-num text-xs font-semibold whitespace-nowrap">
                        {tx.amount_uncertain ? "待核对" : `${tx.amount} ${tx.currency}`}
                      </TableCell>
                      <TableCell className="text-xs">
                        <Badge variant={tx.state === "confirmed" ? "success" : "warning"}>
                          {tx.state_label}
                        </Badge>
                        {tx.reason_label && (
                          <div className="mt-1 text-[11px] text-muted-foreground">
                            {tx.reason_label}
                          </div>
                        )}
                      </TableCell>
                      <TableCell className="pr-5 text-right font-mono-num text-xs whitespace-nowrap text-muted-foreground">
                        {tx.occurred_at}
                      </TableCell>
                    </TableRow>
                  ))}
                </TableBody>
              </Table>
            )}
          </TabsContent>

          <TabsContent value="callbacks" className="mt-0">
            {data.callbacks.length === 0 ? (
              <div className="px-6 py-10 text-center text-sm text-muted-foreground">
                当前所有商户回调均已成功送达。
              </div>
            ) : (
              <Table>
                <TableHeader>
                  <TableRow className="hover:bg-transparent">
                    <TableHead className="pl-5">订单号</TableHead>
                    <TableHead>状态</TableHead>
                    <TableHead>已尝试</TableHead>
                    <TableHead>最近错误</TableHead>
                    <TableHead className="pr-5 text-right">下次重试</TableHead>
                  </TableRow>
                </TableHeader>
                <TableBody>
                  {data.callbacks.map((cb, idx) => (
                    <TableRow
                      key={cb.trade_no || idx}
                      onClick={() =>
                        cb.trade_no &&
                        onNavigate(`${adminPath}/orders/${encodeURIComponent(cb.trade_no)}`)
                      }
                      className="cursor-pointer"
                    >
                      <TableCell className="pl-5 font-mono-num text-xs">
                        <div className="font-semibold text-foreground">
                          {cb.out_trade_no || cb.trade_no}
                        </div>
                        {cb.out_trade_no && cb.trade_no && (
                          <div className="text-[11px] text-muted-foreground">{cb.trade_no}</div>
                        )}
                      </TableCell>
                      <TableCell>
                        <Badge variant={cb.state === "exhausted" ? "destructive" : "warning"}>
                          {cb.state_label}
                        </Badge>
                      </TableCell>
                      <TableCell className="font-mono-num text-xs text-muted-foreground">
                        {cb.attempts} 次
                      </TableCell>
                      <TableCell className="max-w-xs truncate text-xs text-muted-foreground">
                        {cb.last_error_label || cb.last_error || "—"}
                      </TableCell>
                      <TableCell className="pr-5 text-right font-mono-num text-xs whitespace-nowrap text-muted-foreground">
                        {cb.next_at || "—"}
                      </TableCell>
                    </TableRow>
                  ))}
                </TableBody>
              </Table>
            )}
          </TabsContent>

          <TabsContent value="reviews" className="mt-0">
            {data.confirmation_reviews.length === 0 ? (
              <div className="px-6 py-10 text-center text-sm text-muted-foreground">
                当前没有待人工核对的到账确认任务。
              </div>
            ) : (
              <Table>
                <TableHeader>
                  <TableRow className="hover:bg-transparent">
                    <TableHead className="pl-5">收款平台</TableHead>
                    <TableHead>资金事件编号</TableHead>
                    <TableHead className="pr-5 text-right">核对截止时间</TableHead>
                  </TableRow>
                </TableHeader>
                <TableBody>
                  {data.confirmation_reviews.map((rv, idx) => (
                    <TableRow key={`${rv.provider}-${rv.event_id}-${idx}`}>
                      <TableCell className="pl-5 text-xs font-semibold">
                        {rv.provider_label}
                      </TableCell>
                      <TableCell className="font-mono-num text-xs text-muted-foreground break-all">
                        {rv.event_id}
                      </TableCell>
                      <TableCell className="pr-5 text-right font-mono-num text-xs text-muted-foreground">
                        {rv.deadline}
                      </TableCell>
                    </TableRow>
                  ))}
                </TableBody>
              </Table>
            )}
          </TabsContent>
        </Tabs>
      </Card>
    </div>
  );
}
