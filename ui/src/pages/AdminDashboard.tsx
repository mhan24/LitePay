import { useState } from "react";
import { AlertTriangle, ArrowRight, BellRing, CheckCircle2, Clock, ExternalLink, Gauge, History, Radio, RefreshCw, Settings2, ShieldAlert, Wallet } from "lucide-react";
import { navClick } from "../lib/api";
import type { DashboardData } from "../lib/types";
import { Badge, Button, buttonClass, Card, CardContent, CardDescription, CardHeader, CardTitle, cn, EmptyBox, Notice, OrderStatusBadge, PageHeader, Separator, Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "../components/ui";

const fmtDur = (sec: number) => !sec || sec <= 0 ? "0 秒" : sec < 60 ? `${sec} 秒` : Math.floor(sec / 60) < 60 ? `${Math.floor(sec / 60)} 分钟` : `${Math.floor(sec / 3600)} 小时 ${Math.floor((sec % 3600) / 60)} 分`;

export function AdminDashboard({ data, adminPath, onNavigate, onRefresh }: {
  data: DashboardData; adminPath: string; onNavigate: (url: string) => void; onRefresh: () => void;
}) {
  const [refreshing, setRefreshing] = useState(false);
  const [tab, setTab] = useState<"evidence" | "callbacks" | "reviews">("evidence");
  const pendingCb = data.queues.callback_waiting;
  const reviewsTotal = data.queues.cancellation_review_waiting + data.merchant_review_callbacks + data.review_confirmations;

  const kpis = [
    ["就绪收款通道", data.ready_channels, <span className="text-xs text-muted-foreground">/ {data.active_channels} 已启用</span>, data.ready_channels > 0 ? "站内转账轮询运行中" : "暂无可用收款通道", <Radio className="h-4 w-4" />, "bg-accent text-primary"],
    ["待确认回调", pendingCb, data.exhausted_callbacks > 0 && <Badge variant="destructive">{data.exhausted_callbacks} 达上限</Badge>, pendingCb > 0 ? `最早等待 ${fmtDur(data.queues.oldest_callback_seconds)}` : "暂无自动投递任务", <BellRing className="h-4 w-4" />, pendingCb > 0 || data.exhausted_callbacks > 0 ? "bg-[#fff7e6] text-[#d97706] dark:bg-amber-500/15 dark:text-amber-400" : "bg-secondary text-muted-foreground"],
    ["历史补查队列", data.queues.historical_pending, <span className="text-xs text-muted-foreground">项任务</span>, data.queues.historical_pending > 0 ? `剩余窗口 ${fmtDur(data.queues.historical_remaining_seconds)}` : "无积压补扫任务", <History className="h-4 w-4" />, "bg-[#ebf5ff] text-[#0073e6] dark:bg-sky-500/15 dark:text-sky-400"],
    ["待人工复核", reviewsTotal, <span className="text-xs text-muted-foreground">项待核对</span>, `退款复核 ${data.queues.cancellation_review_waiting} · 回调核对 ${data.merchant_review_callbacks} · 结算复核 ${data.review_confirmations}`, reviewsTotal > 0 ? <AlertTriangle className="h-4 w-4" /> : <CheckCircle2 className="h-4 w-4" />, reviewsTotal > 0 ? "bg-[#fff0f3] text-[#df1b41] dark:bg-rose-500/15 dark:text-rose-400" : "bg-[#e6faf5] text-[#0b7a5a] dark:bg-[#00d4b6]/15 dark:text-[#4ef0d4]"],
  ] as const;

  return (
    <div className="space-y-6">
      <PageHeader title="收款概览" desc="实时监控交易所站内通道状态、到账轮询水位与商城回调投递" right={
        <div className="flex items-center gap-2">
          <Button variant="outline" size="sm" onClick={() => { setRefreshing(true); onRefresh(); setTimeout(() => setRefreshing(false), 600); }}><RefreshCw className={cn("h-3.5 w-3.5", refreshing && "animate-spin")} /><span>刷新</span></Button>
          <Button size="sm" onClick={() => onNavigate(`${adminPath}/settings`)}><Settings2 className="h-3.5 w-3.5" /><span>配置通道</span></Button>
        </div>
      } />

      {(data.cancel_warning || data.exhausted_callbacks > 0 || data.queues.cancellation_review_waiting > 0 || data.active_channels === 0) && (
        <div className="space-y-2.5">
          {data.active_channels === 0 && <Notice icon={<Wallet className="mt-0.5 h-4 w-4 shrink-0 text-[#d97706] dark:text-amber-400" />} action={<Button variant="outline" size="xs" onClick={() => onNavigate(`${adminPath}/settings`)}>立即配置</Button>}>尚未启用任何收款平台，买家打开收银台时将无法创建付款指令。</Notice>}
          {data.cancel_warning && <Notice tone="danger" icon={<ShieldAlert className="mt-0.5 h-4 w-4 shrink-0" />}><strong>取消订单同步异常：</strong>失败 {data.cancel_health.failures} · 缺失 {data.cancel_health.missing} · 冲突 {data.cancel_health.conflicts} · 待发现 {data.cancel_health.discovery_pending}{data.cancel_health.last_success ? `（最近成功：${data.cancel_health.last_success}）` : "（尚未收到同步心跳）"}</Notice>}
          {data.exhausted_callbacks > 0 && <Notice tone="danger" icon={<BellRing className="mt-0.5 h-4 w-4 shrink-0" />}>有 <strong>{data.exhausted_callbacks}</strong> 笔已核销订单的商户回调已达重试上限，请及时核查商城服务并手动重发。</Notice>}
          {data.queues.cancellation_review_waiting > 0 && <Notice action={<Button variant="outline" size="xs" onClick={() => document.getElementById("refund-queue")?.scrollIntoView()}>前往处理</Button>}>有 <strong>{data.queues.cancellation_review_waiting}</strong> 笔取消相关的入账流水需要人工核对。</Notice>}
        </div>
      )}

      <div className="grid grid-cols-1 gap-4 sm:grid-cols-2 xl:grid-cols-4">
        {kpis.map(([title, value, suffix, note, icon, iconCls]) => (
          <Card key={title} className="p-5">
            <div className="flex items-center justify-between"><span className="text-xs font-medium text-muted-foreground">{title}</span><span className={cn("flex h-8 w-8 items-center justify-center rounded-lg", iconCls)}>{icon}</span></div>
            <div className="mt-3 flex items-baseline gap-2"><span className="font-mono-num text-3xl font-bold tracking-tight text-foreground">{value}</span>{suffix}</div>
            <p className="mt-1.5 text-xs text-muted-foreground">{note}</p>
          </Card>
        ))}
      </div>

      <section>
        <div className="mb-3 flex items-center justify-between">
          <h2 className="text-sm font-semibold text-foreground">交易所通道健康度</h2>
          <a href={`${adminPath}/settings`} onClick={(e) => navClick(e, `${adminPath}/settings`, onNavigate)} className="inline-flex shrink-0 items-center gap-1 whitespace-nowrap text-xs font-medium text-primary hover:underline">管理通道密钥<ArrowRight className="h-3 w-3" /></a>
        </div>
        <div className="grid grid-cols-1 gap-3.5 sm:grid-cols-2 xl:grid-cols-4">
          {data.channels.map((ch) => (
            <Card key={ch.key} className={cn("p-4 transition-colors hover:border-primary/40", ch.ready && "border-[#00b894]/35")}>
              <div className="flex items-start justify-between gap-2">
                <div className="flex items-center gap-2.5">
                  <div className="flex h-9 w-9 shrink-0 items-center justify-center rounded-lg border border-border/80 bg-muted/60 p-1.5"><img src={ch.logo} alt={ch.name} className={cn("h-5 w-5 object-contain", ch.key === "okx" && "brand-invert-dark")} /></div>
                  <div><div className="text-sm font-semibold text-foreground">{ch.display_name}</div><div className="text-[11px] text-muted-foreground uppercase">{ch.key}</div></div>
                </div>
                {ch.ready ? <Badge variant="success" dot pulse>在线</Badge> : ch.configured ? <Badge variant="warning" dot>待核验</Badge> : <Badge variant="secondary">未启用</Badge>}
              </div>
              <Separator className="my-3" />
              <div className="space-y-1.5 text-xs">
                {ch.has_scan && (
                  <>
                    <div className="flex items-center justify-between text-muted-foreground"><span>最近轮询</span><span className="font-mono-num text-foreground">{ch.last_success || "—"}</span></div>
                    <div className="flex items-center justify-between text-muted-foreground"><span>扫描水位</span><span className="font-mono-num text-foreground">{ch.scanned_until || "—"}</span></div>
                  </>
                )}
                {!ch.ready && <div className="text-muted-foreground">{ch.reason || (ch.configured ? "等待首次轮询完成" : "前往支付配置填写 UID 与只读密钥")}</div>}
                {(ch.last_error || ch.pending_error) && <div className="mt-1.5 rounded-lg bg-[#fff0f3] px-2.5 py-1.5 text-[11px] leading-snug text-[#c01034] break-words dark:bg-rose-500/12 dark:text-rose-300">{ch.last_error || ch.pending_error}</div>}
              </div>
              <a href={`${adminPath}/settings?view=${ch.key}`} onClick={(e) => navClick(e, `${adminPath}/settings?view=${ch.key}`, onNavigate)} className="mt-3 inline-flex items-center gap-1 text-xs font-medium text-muted-foreground transition hover:text-primary">配置此通道<ExternalLink className="h-3 w-3" /></a>
            </Card>
          ))}
        </div>
      </section>

      <div className="grid grid-cols-1 gap-6 xl:grid-cols-12">
        <Card className="overflow-hidden xl:col-span-8">
          <div className="flex items-center justify-between gap-3 border-b border-border px-5 py-4">
            <div><CardTitle>最新订单</CardTitle><CardDescription className="mt-1">点击任意订单查看付款指令、关联流水与回调日志</CardDescription></div>
            <a href={`${adminPath}/orders`} onClick={(e) => navClick(e, `${adminPath}/orders`, onNavigate)} className={buttonClass("ghost", "xs", "shrink-0 whitespace-nowrap text-primary")}>全部订单<ArrowRight className="h-3.5 w-3.5" /></a>
          </div>
          {data.orders.length === 0 ? <EmptyBox text="暂无订单记录。配置收款通道并通过 BEpusdt 下单后将自动显示。" /> : (
            <Table>
              <TableHeader><TableRow className="hover:bg-transparent"><TableHead className="pl-5">订单号 / 商品</TableHead><TableHead>渠道</TableHead><TableHead className="text-right">应付金额</TableHead><TableHead>状态</TableHead><TableHead className="pr-5 text-right">创建时间</TableHead></TableRow></TableHeader>
              <TableBody>
                {data.orders.map((o) => (
                  <TableRow key={o.trade_no} onClick={() => onNavigate(`${adminPath}/orders/${encodeURIComponent(o.trade_no)}`)} className="cursor-pointer">
                    <TableCell className="pl-5"><div className="font-mono-num text-xs font-semibold text-foreground">{o.out_trade_no}</div><div className="mt-0.5 max-w-[220px] truncate text-xs text-muted-foreground">{o.name || o.trade_no}</div></TableCell>
                    <TableCell className="whitespace-nowrap text-xs font-medium text-foreground">{o.provider_label || "未选择"}</TableCell>
                    <TableCell className="text-right whitespace-nowrap font-mono-num text-xs">{o.has_pay ? <span className="font-semibold text-foreground">{o.pay_amount} <span className="font-normal text-muted-foreground">{o.currency}</span></span> : <span className="text-muted-foreground">${o.original}</span>}</TableCell>
                    <TableCell className="whitespace-nowrap"><OrderStatusBadge status={o.status} /></TableCell>
                    <TableCell className="pr-5 text-right font-mono-num text-xs whitespace-nowrap text-muted-foreground">{o.created_short}</TableCell>
                  </TableRow>
                ))}
              </TableBody>
            </Table>
          )}
        </Card>

        <div className="space-y-4 xl:col-span-4">
          <Card>
            <CardHeader className="flex-row items-center justify-between space-y-0 pb-3"><CardTitle id="refund-queue">已取消入账复核</CardTitle><Badge variant={data.cancellation_review_queue.length > 0 ? "warning" : "success"}>{data.queues.cancellation_review_waiting} 笔</Badge></CardHeader>
            <CardContent>
              {data.cancellation_review_queue.length === 0 ? <p className="text-xs text-muted-foreground">当前没有待人工登记退款的已取消订单。</p> : (
                <div className="space-y-2">
                  {data.cancellation_review_queue.map((item) => {
                    const href = `${adminPath}/orders/${encodeURIComponent(item.trade_no)}`;
                    return (
                      <a key={`${item.trade_no}-${item.provider}-${item.event_id}`} href={href} onClick={(e) => navClick(e, href, onNavigate)} className="flex items-center justify-between rounded-lg border border-[#f5a623]/30 bg-[#fff7e6]/70 px-3 py-2 text-xs transition hover:bg-[#fff7e6] dark:bg-amber-500/10">
                        <div className="min-w-0"><div className="truncate font-mono-num font-semibold text-foreground">{item.trade_no}</div><div className="mt-0.5 truncate text-[11px] text-muted-foreground">{item.provider_label} · {item.event_id}</div></div>
                        <ArrowRight className="h-3.5 w-3.5 shrink-0 text-[#d97706]" />
                      </a>
                    );
                  })}
                </div>
              )}
            </CardContent>
          </Card>

          <Card>
            <CardHeader className="flex-row items-center gap-2 space-y-0 pb-3"><Gauge className="h-4 w-4 text-primary" /><CardTitle>运行遥测</CardTitle></CardHeader>
            <CardContent>
              <dl className="space-y-2.5 text-xs">
                {[
                  ...(data.binance_usage ? [["Binance 请求计数", data.binance_usage.requests], ["Binance 分钟权重", data.binance_usage.minute_uid_weight]] : []),
                  ["取消同步心跳", data.cancel_health.last_success || (data.cancel_required ? "未上报" : "未启用")],
                  ["等待自动结算复核", data.queues.final_review_waiting], ["商户人工核对回调", data.merchant_review_callbacks],
                ].map(([k, v]) => <div key={String(k)} className="flex items-center justify-between"><dt className="text-muted-foreground">{k}</dt><dd className="font-mono-num font-semibold text-foreground">{v}</dd></div>)}
              </dl>
              {data.ton_checkpoints.length > 0 && (
                <>
                  <Separator className="my-3.5" />
                  <div className="text-[11px] font-semibold text-muted-foreground">TON 检查点 ({data.ton_checkpoints.length})</div>
                  <div className="mt-1.5 space-y-1">{data.ton_checkpoints.slice(0, 3).map((cp, i) => <div key={i} className="flex items-center justify-between font-mono-num text-[11px] text-muted-foreground"><span>LT {cp.lt}</span><span>{cp.pages} 页</span></div>)}</div>
                </>
              )}
            </CardContent>
          </Card>
        </div>
      </div>

      <Card className="overflow-hidden">
        <div className="flex flex-wrap items-center justify-between gap-3 border-b border-border px-5 py-3.5">
          <div className="inline-flex max-w-full items-center gap-1 overflow-x-auto rounded-lg bg-muted p-1">
            {([["evidence", "未匹配流水", data.evidence.length], ["callbacks", "待确认通知", data.callbacks.length], ["reviews", "待人工复核", data.confirmation_reviews.length]] as const).map(([key, label, count]) => (
              <button key={key} type="button" onClick={() => setTab(key)} className={cn("inline-flex items-center gap-1.5 rounded-md px-3 py-1.5 text-xs font-medium whitespace-nowrap transition cursor-pointer", tab === key ? "bg-card text-foreground shadow-xs" : "text-muted-foreground hover:text-foreground")}>
                <span>{label}</span><span className="rounded-full bg-primary/12 px-1.5 font-mono-num text-[10px] text-primary">{count}</span>
              </button>
            ))}
          </div>
          <span className="flex items-center gap-1.5 text-xs text-muted-foreground"><Clock className="h-3.5 w-3.5" /><span>近期记录</span></span>
        </div>

        {tab === "evidence" && (data.evidence.length === 0 ? <EmptyBox text="暂无未匹配或异常的站内入账流水。" className="py-10" /> : (
          <Table>
            <TableHeader><TableRow className="hover:bg-transparent"><TableHead className="pl-5">平台 / 事件编号</TableHead><TableHead>收款账号</TableHead><TableHead className="text-right">金额</TableHead><TableHead>状态 / 原因</TableHead><TableHead className="pr-5 text-right">到账时间</TableHead></TableRow></TableHeader>
            <TableBody>
              {data.evidence.map((tx) => (
                <TableRow key={`${tx.provider}-${tx.event_id}`}>
                  <TableCell className="pl-5 text-xs"><div className="font-semibold text-foreground">{tx.provider_label}</div><div className="mt-0.5 font-mono-num text-[11px] text-muted-foreground break-all">{tx.event_id}</div></TableCell>
                  <TableCell className="font-mono-num text-xs text-muted-foreground">{tx.receiver || "—"}</TableCell>
                  <TableCell className="text-right font-mono-num text-xs font-semibold whitespace-nowrap">{tx.amount_uncertain ? "待核对" : `${tx.amount} ${tx.currency}`}</TableCell>
                  <TableCell className="text-xs"><Badge variant={tx.state === "confirmed" ? "success" : "warning"}>{tx.state_label}</Badge>{tx.reason_label && <div className="mt-1 text-[11px] text-muted-foreground">{tx.reason_label}</div>}</TableCell>
                  <TableCell className="pr-5 text-right font-mono-num text-xs whitespace-nowrap text-muted-foreground">{tx.occurred_at}</TableCell>
                </TableRow>
              ))}
            </TableBody>
          </Table>
        ))}

        {tab === "callbacks" && (data.callbacks.length === 0 ? <EmptyBox text="当前没有待处理的商户回调。" className="py-10" /> : (
          <Table>
            <TableHeader><TableRow className="hover:bg-transparent"><TableHead className="pl-5">订单号</TableHead><TableHead>状态</TableHead><TableHead>已尝试</TableHead><TableHead>最近错误</TableHead><TableHead className="pr-5 text-right">下次重试</TableHead></TableRow></TableHeader>
            <TableBody>
              {data.callbacks.map((cb, idx) => (
                <TableRow key={cb.trade_no || idx} onClick={() => cb.trade_no && onNavigate(`${adminPath}/orders/${encodeURIComponent(cb.trade_no)}`)} className="cursor-pointer">
                  <TableCell className="pl-5 font-mono-num text-xs"><div className="font-semibold text-foreground">{cb.out_trade_no || cb.trade_no}</div>{cb.out_trade_no && cb.trade_no && <div className="text-[11px] text-muted-foreground">{cb.trade_no}</div>}</TableCell>
                  <TableCell><Badge variant={cb.state === "exhausted" ? "destructive" : "warning"}>{cb.state_label}</Badge></TableCell>
                  <TableCell className="font-mono-num text-xs text-muted-foreground">{cb.attempts} 次</TableCell>
                  <TableCell className="max-w-xs truncate text-xs text-muted-foreground">{cb.last_error_label || cb.last_error || "—"}</TableCell>
                  <TableCell className="pr-5 text-right font-mono-num text-xs whitespace-nowrap text-muted-foreground">{cb.next_at || "—"}</TableCell>
                </TableRow>
              ))}
            </TableBody>
          </Table>
        ))}

        {tab === "reviews" && (data.confirmation_reviews.length === 0 ? <EmptyBox text="当前没有待人工核对的到账确认任务。" className="py-10" /> : (
          <Table>
            <TableHeader><TableRow className="hover:bg-transparent"><TableHead className="pl-5">收款平台</TableHead><TableHead>资金事件编号</TableHead><TableHead>关联订单</TableHead><TableHead className="pr-5 text-right">核对截止时间</TableHead></TableRow></TableHeader>
            <TableBody>
              {data.confirmation_reviews.map((rv) => {
                const target = rv.trade_no || rv.candidate_trade_no;
                const href = target && `${adminPath}/orders/${encodeURIComponent(target)}`;
                return <TableRow key={`${rv.provider}-${rv.event_id}`}>
                  <TableCell className="pl-5 text-xs font-semibold">{rv.provider_label}</TableCell>
                  <TableCell className="font-mono-num text-xs text-muted-foreground break-all">{rv.event_id}</TableCell>
                  <TableCell className="font-mono-num text-xs">
                    {href ? <a href={href} onClick={(e) => navClick(e, href, onNavigate)} className="text-primary hover:underline">{rv.trade_no || "查看候选订单"}</a> : "未关联"}
                  </TableCell>
                  <TableCell className="pr-5 text-right font-mono-num text-xs text-muted-foreground">{rv.deadline}</TableCell>
                </TableRow>;
              })}
            </TableBody>
          </Table>
        ))}
      </Card>
    </div>
  );
}
