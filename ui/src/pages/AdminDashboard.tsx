import { useMemo, useState } from "react";
import { Activity, BellRing, Clock, Gauge, History, RotateCw, Settings, ShieldAlert, Wallet, FileSearch, ArrowRight, ChevronRight } from "kubai-icons-react/line";
import { navClick } from "../lib/api";
import { useT } from "../lib/i18n";
import type { DashboardData } from "../lib/types";
import {
  Badge,
  Button,
  Card,
  CardContent,
  CardHeader,
  CardTitle,
  EmptyBox,
  Notice,
  OrderStatusBadge,
  PageHeader,
  Separator,
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "../components/ui";

const fmtDur = (sec: number) =>
  !sec || sec <= 0
    ? "0 秒"
    : sec < 60
      ? `${sec} 秒`
      : Math.floor(sec / 60) < 60
        ? `${Math.floor(sec / 60)} 分钟`
        : `${Math.floor(sec / 3600)} 小时 ${Math.floor((sec % 3600) / 60)} 分`;

function DailyChart({ days }: { days: Array<{ date: string; count: number; amount: string }> }) {
  const t = useT();
  const W = 720, H = 152, PAD = { top: 14, right: 10, bottom: 22, left: 44 };
  const [hover, setHover] = useState(-1);
  const rows = useMemo(() => days.map((d) => ({ ...d, value: Number(d.amount) || 0 })), [days]);
  const max = useMemo(() => {
    const raw = Math.max(0, ...rows.map((r) => r.value));
    if (raw <= 0) return 0;
    const p = 10 ** Math.floor(Math.log10(raw));
    return ([1, 2, 2.5, 5, 10].find((m) => m * p >= raw) ?? 10) * p;
  }, [rows]);
  const band = (W - PAD.left - PAD.right) / Math.max(1, rows.length);
  const x = (i: number) => PAD.left + band * (i + 0.5);
  const y = (v: number) => PAD.top + (H - PAD.top - PAD.bottom) * (1 - (max ? v / max : 0));
  const line = rows.map((r, i) => `${i ? "L" : "M"}${x(i)},${y(r.value)}`).join(" ");
  const ticks = max > 0 ? [0, 0.5, 1].map((f) => max * f) : [0];
  const hovered = hover >= 0 ? rows[hover] : null;
  const fmtTick = (v: number) => (v >= 1000 ? `${(v / 1000).toFixed(v % 1000 ? 1 : 0)}k` : String(Math.round(v)));

  if (!rows.length || max === 0) return <p className="caption py-6 text-center">{t("dailyChartEmpty")}</p>;

  return (
    <div className="relative">
      <svg viewBox={`0 0 ${W} ${H}`} className="h-auto w-full" role="img" aria-label={t("dailyChartTitle")}>
        <g fontSize="10" fill="var(--sub)">
          {ticks.map((tk, i) => (
            <g key={i}>
              <line x1={PAD.left} x2={W - PAD.right} y1={y(tk)} y2={y(tk)} stroke="var(--line)" strokeDasharray="3 4" />
              <text x={PAD.left - 6} y={y(tk) + 3} textAnchor="end">{fmtTick(tk)}</text>
            </g>
          ))}
        </g>
        <defs>
          <linearGradient id="lp-vol" x2="0" y2="1">
            <stop stopColor="var(--ink)" stopOpacity=".16" />
            <stop offset="1" stopColor="var(--ink)" stopOpacity="0" />
          </linearGradient>
        </defs>
        <path d={`${line} V${y(0)} H${x(0)} Z`} fill="url(#lp-vol)" />
        <path d={line} fill="none" stroke="var(--ink)" strokeWidth="2.2" strokeLinejoin="round" strokeLinecap="round" />
        {rows.map((r, i) => (
          <g key={r.date}>
            <circle cx={x(i)} cy={y(r.value)} r={hover === i ? 4.5 : 2.8} stroke="var(--ink)" strokeWidth="2" fill="var(--surface)" />
            {i % 2 === rows.length % 2 && (
              <text x={x(i)} y={H - 5} textAnchor="middle" fontSize="10" fill="var(--sub)">
                {r.date.slice(5)}
              </text>
            )}
            <rect
              x={PAD.left + i * band} y={PAD.top} width={band} height={H - PAD.top - PAD.bottom}
              fill="transparent"
              onMouseEnter={() => setHover(i)} onMouseLeave={() => setHover(-1)}
            />
          </g>
        ))}
      </svg>
      {hovered && (
        <div
          className="pointer-events-none absolute top-0 rounded-[10px] border border-border bg-card px-3 py-1.5 text-xs shadow-[var(--lift)]"
          style={{ left: `clamp(0px, calc(${((PAD.left + hover * band + band / 2) / W) * 100}% - 64px), calc(100% - 148px))` }}
        >
          <div className="font-semibold text-foreground">{hovered.date}</div>
          <div className="font-mono-num text-muted-foreground">${hovered.amount} · {hovered.count} 笔</div>
        </div>
      )}
    </div>
  );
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
  onRefresh: () => Promise<void>;
}) {
  const [refreshing, setRefreshing] = useState(false);
  const [tab, setTab] = useState<"evidence" | "callbacks" | "reviews">("evidence");
  const t = useT();
  const pendingCb = data.queues.callback_waiting;
  const reviewsTotal = data.queues.cancellation_review_waiting + data.merchant_review_callbacks + data.review_confirmations;

  const stats = [
    [t("statReadyChannels"), data.ready_channels, Activity, `共启用 ${data.active_channels} 个通道`],
    [t("statPendingCallbacks"), pendingCb, BellRing, pendingCb ? `最早等待 ${fmtDur(data.queues.oldest_callback_seconds)}` : "暂无自动投递任务"],
    [
      t("statHistoricalQueue"),
      data.queues.historical_pending,
      History,
      data.queues.historical_pending ? `剩余窗口 ${fmtDur(data.queues.historical_remaining_seconds)}` : "无积压补查任务",
    ],
    [
      t("statManualReviews"),
      reviewsTotal,
      FileSearch,
      `退款复核 ${data.queues.cancellation_review_waiting} · 回调核对 ${data.merchant_review_callbacks} · 结算复核 ${data.review_confirmations}`,
    ],
  ] as const;
  return (
    <div className="workspace">
      <PageHeader
        title={t("navDashboard")}
        right={
          <div className="flex gap-2">
            <Button
              variant="outline"
              size="sm"
              loading={refreshing}
              onClick={async () => {
                setRefreshing(true);
                try {
                  await onRefresh();
                } finally {
                  setRefreshing(false);
                }
              }}
            >
              <RotateCw trigger="auto" />
              {t("refresh")}
            </Button>
            <Button size="sm" onClick={() => onNavigate(adminPath + "/settings")}>
              <Settings trigger="auto" />
              {t("configureChannels")}
            </Button>
          </div>
        }
      />
      {(data.cancel_warning || data.exhausted_callbacks > 0 || data.queues.cancellation_review_waiting > 0 || data.active_channels === 0) && (
        <div className="space-y-2.5">
          {data.active_channels === 0 && (
            <Notice
              icon={<Wallet className="mt-0.5 h-4 w-4 shrink-0 text-warning" />}
              action={
                <Button variant="outline" size="xs" onClick={() => onNavigate(`${adminPath}/settings`)}>
                  立即配置
                </Button>
              }
            >
              尚未启用收款通道。请先配置交易所，买家才能在收银台付款。
            </Notice>
          )}
          {data.cancel_warning && (
            <Notice tone="danger" icon={<ShieldAlert className="mt-0.5 h-4 w-4 shrink-0" />}>
              <strong>取消订单同步异常：</strong>失败 {data.cancel_health.failures} · 缺失 {data.cancel_health.missing} · 冲突{" "}
              {data.cancel_health.conflicts} · 待发现 {data.cancel_health.discovery_pending}
              {data.cancel_health.last_success ? `（最近成功：${data.cancel_health.last_success}）` : "（尚未收到同步心跳）"}
            </Notice>
          )}
          {data.exhausted_callbacks > 0 && (
            <Notice tone="danger" icon={<BellRing className="mt-0.5 h-4 w-4 shrink-0" />}>
              有 <strong>{data.exhausted_callbacks}</strong> 笔已核销订单的商户回调已达重试上限，请及时核查商城服务并手动重发。
            </Notice>
          )}
          {data.queues.cancellation_review_waiting > 0 && (
            <Notice
              action={
                <Button variant="outline" size="xs" onClick={() => document.getElementById("refund-queue")?.scrollIntoView()}>
                  前往处理
                </Button>
              }
            >
              有 <strong>{data.queues.cancellation_review_waiting}</strong> 笔取消相关的入账流水需要人工核对。
            </Notice>
          )}
        </div>
      )}

      <section className="metrics studio-hero" aria-label="收款指标">
        {stats.map(([title, value, Icon, note]) => (
          <div key={title}>
            <div>
              <Icon size={16} strokeWidth={1.85} trigger="none" />
              <span>{title}</span>
            </div>
            <strong className="font-mono-num">{value}</strong>
            <p>{note}</p>
          </div>
        ))}
      </section>
      {data.daily && data.daily.length > 0 && (
        <Card>
          <CardHeader>
            <CardTitle>{t("dailyChartTitle")}</CardTitle>
            <span className="caption">{t("dailyChartSub")}</span>
          </CardHeader>
          <CardContent>
            <DailyChart days={data.daily} />
          </CardContent>
        </Card>
      )}
      <div className="overview-grid">
        <Card className="recent">
          <CardHeader>
            <CardTitle>{t("recentOrders")}</CardTitle>
            <a href={adminPath + "/orders"} onClick={(e) => navClick(e, adminPath + "/orders", onNavigate)} className="more">
              {t("allOrders")}
              <ArrowRight size={16} trigger="auto" />
            </a>
          </CardHeader>
          {data.orders.length === 0 ? (
            <EmptyBox text="暂无订单。启用收款通道后，商城通过 BEpusdt 创建的订单会显示在这里。" />
          ) : (
            <div className="recent-list">
              {data.orders.map((o) => {
                const url = adminPath + "/orders/" + encodeURIComponent(o.trade_no);
                return (
                  <a key={o.trade_no} href={url} onClick={(e) => navClick(e, url, onNavigate)}>
                    <div>
                      <b>{o.name || o.out_trade_no}</b>
                      <small>{o.name ? o.out_trade_no : o.trade_no}</small>
                    </div>
                    <div>
                      <b>{o.provider_label || "未选择"}</b>
                      <small>{o.created_short}</small>
                    </div>
                    <strong>{o.has_pay ? o.pay_amount + " " + o.currency : "$" + o.original}</strong>
                    <OrderStatusBadge status={o.status} />
                    <ChevronRight size={16} trigger="auto" />
                  </a>
                );
              })}
            </div>
          )}
        </Card>
        <Card className="channels">
          <CardHeader>
            <CardTitle>{t("exchangeChannels")}</CardTitle>
            <span className="caption">{t("recentPoll")}</span>
          </CardHeader>
          {data.channels.map((ch) => {
            const url = adminPath + "/settings?view=" + ch.key;
            return (
              <a key={ch.key} href={url} onClick={(e) => navClick(e, url, onNavigate)}>
                {ch.logo ? <img width="32" height="32" alt="" src={ch.logo} /> : <Wallet />}
                <div>
                  <b>{ch.display_name || ch.name}</b>
                  {ch.has_scan && <small>扫描水位 {ch.scanned_until || "—"}</small>}
                </div>
                <div>
                  <Badge variant={ch.ready ? "success" : ch.configured ? "warning" : "secondary"} dot>
                    {ch.ready ? "在线" : ch.configured ? "待核验" : "未启用"}
                  </Badge>
                  {ch.has_scan && <small>{ch.last_success || "—"}</small>}
                </div>
                {!ch.ready && <p>{ch.reason || (ch.configured ? "等待首次轮询完成" : "前往支付配置填写 UID 与只读密钥")}</p>}
                {(ch.last_error || ch.pending_error) && <p>{ch.last_error || ch.pending_error}</p>}
              </a>
            );
          })}
          {!data.channels.length && <EmptyBox text="暂无收款通道" />}
        </Card>
      </div>
      <div className="operations">
        <Card>
          <CardHeader className="flex-row items-center justify-between space-y-0 pb-3">
            <CardTitle id="refund-queue">已取消入账复核</CardTitle>
            <Badge variant={data.cancellation_review_queue.length > 0 ? "warning" : "success"}>{data.queues.cancellation_review_waiting} 笔</Badge>
          </CardHeader>
          <CardContent>
            {data.cancellation_review_queue.length === 0 ? (
              <p className="text-xs text-muted-foreground">当前没有待人工登记退款的已取消订单。</p>
            ) : (
              <div className="space-y-2">
                {data.cancellation_review_queue.map((item) => {
                  const href = `${adminPath}/orders/${encodeURIComponent(item.trade_no)}`;
                  return (
                    <a
                      key={`${item.trade_no}-${item.provider}-${item.event_id}`}
                      href={href}
                      onClick={(e) => navClick(e, href, onNavigate)}
                      className="flex items-center justify-between rounded-lg border border-warning/30 bg-caution/70 px-3 py-2 text-xs transition hover:bg-caution"
                    >
                      <div className="min-w-0">
                        <div className="truncate font-mono-num font-semibold text-foreground">{item.trade_no}</div>
                        <div className="mt-0.5 truncate text-xs text-muted-foreground">
                          {item.provider_label} · {item.event_id}
                        </div>
                      </div>
                      <ArrowRight className="h-3.5 w-3.5 shrink-0 text-warning" />
                    </a>
                  );
                })}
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
              {[
                ...(data.binance_usage
                  ? [
                      ["Binance 请求计数", data.binance_usage.requests],
                      ["Binance 分钟权重", data.binance_usage.minute_uid_weight],
                    ]
                  : []),
                ["取消同步心跳", data.cancel_health.last_success || (data.cancel_required ? "未上报" : "未启用")],
                ["等待自动结算复核", data.queues.final_review_waiting],
                ["商户人工核对回调", data.merchant_review_callbacks],
              ].map(([k, v]) => (
                <div key={String(k)} className="flex items-center justify-between">
                  <dt className="text-muted-foreground">{k}</dt>
                  <dd className="font-mono-num font-semibold text-foreground">{v}</dd>
                </div>
              ))}
            </dl>
            {data.ton_checkpoints.length > 0 && (
              <>
                <Separator className="my-3.5" />
                <div className="text-xs font-semibold text-muted-foreground">TON 检查点 ({data.ton_checkpoints.length})</div>
                <div className="mt-1.5 space-y-1">
                  {data.ton_checkpoints.slice(0, 3).map((cp, i) => (
                    <div key={i} className="flex items-center justify-between font-mono-num text-xs text-muted-foreground">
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
      <Card className="queues">
        <div className="tabline">
          <div className="tabs">
            {(
              [
                ["evidence", t("tabEvidence"), data.evidence.length],
                ["callbacks", t("tabCallbacks"), data.callbacks.length],
                ["reviews", t("tabReviews"), data.confirmation_reviews.length],
              ] as const
            ).map(([key, label, count]) => (
              <button key={key} type="button" onClick={() => setTab(key)} aria-pressed={tab === key}>
                {label}
                <span>{count}</span>
              </button>
            ))}
          </div>
          <span className="flex items-center gap-1.5 text-xs text-muted-foreground">
            <Clock className="h-3.5 w-3.5" />
            <span>近期记录</span>
          </span>
        </div>

        {tab === "evidence" &&
          (data.evidence.length === 0 ? (
            <EmptyBox text="暂无未匹配或异常的入账流水。" className="py-10" />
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
                      <div className="mt-0.5 font-mono-num text-xs text-muted-foreground wrap-anywhere">{tx.event_id}</div>
                    </TableCell>
                    <TableCell className="font-mono-num text-xs text-muted-foreground">{tx.receiver || "—"}</TableCell>
                    <TableCell className="text-right font-mono-num text-xs font-semibold whitespace-nowrap">
                      {tx.amount_uncertain ? "待核对" : `${tx.amount} ${tx.currency}`}
                    </TableCell>
                    <TableCell className="text-xs">
                      <Badge variant={tx.state === "confirmed" ? "success" : "warning"}>{tx.state_label}</Badge>
                      {tx.reason_label && <div className="mt-1 text-xs text-muted-foreground">{tx.reason_label}</div>}
                    </TableCell>
                    <TableCell className="pr-5 text-right font-mono-num text-xs whitespace-nowrap text-muted-foreground">
                      {tx.occurred_at}
                    </TableCell>
                  </TableRow>
                ))}
              </TableBody>
            </Table>
          ))}

        {tab === "callbacks" &&
          (data.callbacks.length === 0 ? (
            <EmptyBox text="当前没有待处理的商户回调。" className="py-10" />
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
                    onClick={() => cb.trade_no && onNavigate(`${adminPath}/orders/${encodeURIComponent(cb.trade_no)}`)}
                    className="cursor-pointer"
                  >
                    <TableCell className="pl-5 font-mono-num text-xs">
                      <div className="font-semibold text-foreground">{cb.out_trade_no || cb.trade_no}</div>
                      {cb.out_trade_no && cb.trade_no && <div className="text-xs text-muted-foreground">{cb.trade_no}</div>}
                    </TableCell>
                    <TableCell>
                      <Badge variant={cb.state === "exhausted" ? "destructive" : "warning"}>{cb.state_label}</Badge>
                    </TableCell>
                    <TableCell className="font-mono-num text-xs text-muted-foreground">{cb.attempts} 次</TableCell>
                    <TableCell className="max-w-xs truncate text-xs text-muted-foreground">{cb.last_error_label || cb.last_error || "—"}</TableCell>
                    <TableCell className="pr-5 text-right font-mono-num text-xs whitespace-nowrap text-muted-foreground">
                      {cb.next_at || "—"}
                    </TableCell>
                  </TableRow>
                ))}
              </TableBody>
            </Table>
          ))}

        {tab === "reviews" &&
          (data.confirmation_reviews.length === 0 ? (
            <EmptyBox text="当前没有待人工核对的到账确认任务。" className="py-10" />
          ) : (
            <Table>
              <TableHeader>
                <TableRow className="hover:bg-transparent">
                  <TableHead className="pl-5">收款平台</TableHead>
                  <TableHead>资金事件编号</TableHead>
                  <TableHead>关联订单</TableHead>
                  <TableHead className="pr-5 text-right">核对截止时间</TableHead>
                </TableRow>
              </TableHeader>
              <TableBody>
                {data.confirmation_reviews.map((rv) => {
                  const target = rv.trade_no || rv.candidate_trade_no;
                  const href = target && `${adminPath}/orders/${encodeURIComponent(target)}`;
                  return (
                    <TableRow key={`${rv.provider}-${rv.event_id}`}>
                      <TableCell className="pl-5 text-xs font-semibold">{rv.provider_label}</TableCell>
                      <TableCell className="font-mono-num text-xs text-muted-foreground wrap-anywhere">{rv.event_id}</TableCell>
                      <TableCell className="font-mono-num text-xs">
                        {href ? (
                          <a href={href} onClick={(e) => navClick(e, href, onNavigate)} className="text-primary hover:underline">
                            {rv.trade_no || "查看候选订单"}
                          </a>
                        ) : (
                          "未关联"
                        )}
                      </TableCell>
                      <TableCell className="pr-5 text-right font-mono-num text-xs text-muted-foreground">{rv.deadline}</TableCell>
                    </TableRow>
                  );
                })}
              </TableBody>
            </Table>
          ))}
      </Card>
    </div>
  );
}
