import { useState } from "react";
import { ExternalLink, RotateCw, Search, CircleX, ChevronLeft, ChevronRight } from "kubai-icons-react/line";
import { navClick, runFormAction } from "../lib/api";
import { useT } from "../lib/i18n";
import type { OrderItem, OrdersData } from "../lib/types";
import {
  Button,
  Card,
  cn,
  ConfirmDialog,
  EmptyBox,
  Input,
  OrderStatusBadge,
  PageHeader,
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "../components/ui";

export function AdminOrders({
  data,
  adminPath,
  onNavigate,
  onRefresh,
}: {
  data: OrdersData;
  adminPath: string;
  onNavigate: (url: string) => void;
  onRefresh: () => Promise<void>;
}) {
  const [query, setQuery] = useState(data.query || "");
  const [closing, setClosing] = useState<OrderItem | null>(null);
  const [busy, setBusy] = useState(false);
  const t = useT();

  const buildURL = (opts: { q?: string; status?: string; page?: number }) => {
    const p = new URLSearchParams();
    const q = opts.q !== undefined ? opts.q : data.query;
    const st = opts.status !== undefined ? opts.status : data.status;
    if (q) p.set("q", q);
    if (st) p.set("status", st);
    if ((opts.page ?? 1) > 1) p.set("page", String(opts.page));
    return p.size ? `${adminPath}/orders?${p}` : `${adminPath}/orders`;
  };

  const handleClose = async () => {
    if (!closing || busy) return;
    setBusy(true);
    const ok = await runFormAction(
      `${adminPath}/orders/${encodeURIComponent(closing.trade_no)}/close`,
      { csrf: data.base.csrf },
      {
        okMsg: "订单已关闭",
        errMsg: "关闭订单失败",
      }
    );
    if (ok) {
      setClosing(null);
      await onRefresh();
    }
    setBusy(false);
  };

  return (
    <div className="workspace">
      <PageHeader
        title={t("ordersTitle")}
        right={
          <Button variant="outline" size="sm" disabled={busy} onClick={onRefresh}>
            <RotateCw className="h-3.5 w-3.5" />
            <span>{t("refreshList")}</span>
          </Button>
        }
      />

      <Card className="orders-panel">
        <div className="filters">
          <form
            role="search"
            onSubmit={(e) => {
              e.preventDefault();
              onNavigate(buildURL({ q: query.trim(), page: 1 }));
            }}
          >
            <div className="search">
              <Search size={18} />
              <Input
                type="search"
                aria-label="搜索订单"
                value={query}
                onChange={(e) => setQuery(e.target.value)}
                placeholder={t("searchOrdersPlaceholder")}
              />
              {query && (
                <button
                  type="button"
                  onClick={() => {
                    setQuery("");
                    if (data.query) onNavigate(buildURL({ q: "", page: 1 }));
                  }}
                  aria-label="清除搜索"
                >
                  <CircleX className="h-3.5 w-3.5" />
                </button>
              )}
            </div>
            <Button type="submit" size="sm">
              {t("searchBtn")}
            </Button>
          </form>
          <div className="tabs">
            {data.status_filters.map((f) => (
              <button
                key={f.value || "all"}
                type="button"
                onClick={() => onNavigate(buildURL({ status: f.value, page: 1 }))}
                aria-pressed={f.active}
              >
                {f.label}
              </button>
            ))}
          </div>
        </div>
        {data.orders.length === 0 ? (
          <EmptyBox
            text="没有符合条件的订单"
            className="py-16"
            action={
              (data.query || data.status) && (
                <Button variant="outline" size="sm" onClick={() => onNavigate(`${adminPath}/orders`)}>
                  重置筛选条件
                </Button>
              )
            }
          />
        ) : (
          <Table className="order-index">
            <TableHeader>
              <TableRow>
                <TableHead className="pl-5">商户订单号 / 网关单号</TableHead>
                <TableHead>商品名称</TableHead>
                <TableHead>渠道与收款号</TableHead>
                <TableHead className="text-right">应付 / 原价</TableHead>
                <TableHead>状态</TableHead>
                <TableHead>创建时间</TableHead>
                <TableHead className="pr-5 text-right">操作</TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {data.orders.map((o) => {
                const detailURL = `${adminPath}/orders/${encodeURIComponent(o.trade_no)}`;
                return (
                  <TableRow key={o.trade_no}>
                    <TableCell className="pl-5">
                      <a
                        href={detailURL}
                        onClick={(e) => navClick(e, detailURL, onNavigate)}
                        className="font-mono-num text-xs font-semibold text-primary hover:underline"
                      >
                        {o.out_trade_no}
                      </a>
                      <div className="mt-0.5 font-mono-num text-xs text-muted-foreground">{o.trade_no}</div>
                    </TableCell>
                    <TableCell className="max-w-[200px]">
                      <div className="wrap-anywhere">{o.name || "—"}</div>
                    </TableCell>
                    <TableCell className="whitespace-nowrap">
                      <div className="text-xs font-medium text-foreground">{o.provider_label || "未选方式"}</div>
                      {o.receiver && <div className="mt-0.5 font-mono-num text-xs text-muted-foreground">UID {o.receiver}</div>}
                    </TableCell>
                    <TableCell className="text-right whitespace-nowrap">
                      <div className={cn("font-mono-num text-xs", o.has_pay ? "font-semibold text-foreground" : "text-muted-foreground")}>
                        {o.has_pay ? (
                          <>
                            {o.pay_amount} <span className="font-normal text-muted-foreground">{o.currency}</span>
                          </>
                        ) : (
                          "—"
                        )}
                      </div>
                      <div className="mt-0.5 font-mono-num text-xs text-muted-foreground">原价 ${o.original}</div>
                    </TableCell>
                    <TableCell className="whitespace-nowrap">
                      <OrderStatusBadge status={o.status} />
                    </TableCell>
                    <TableCell className="font-mono-num text-xs whitespace-nowrap text-muted-foreground">{o.created_short}</TableCell>
                    <TableCell className="pr-5 text-right whitespace-nowrap">
                      <div className="inline-flex items-center gap-1.5">
                        <Button variant="ghost" size="xs" onClick={() => onNavigate(detailURL)}>
                          详情
                          <ExternalLink className="h-3 w-3" />
                        </Button>
                        {(o.status === "PENDING" || o.status === "READY") && (
                          <Button
                            variant="ghost"
                            size="xs"
                            disabled={busy}
                            className="text-destructive hover:bg-destructive/10 hover:text-destructive"
                            onClick={() => setClosing(o)}
                          >
                            <CircleX className="h-3.5 w-3.5" />
                            关闭
                          </Button>
                        )}
                      </div>
                    </TableCell>
                  </TableRow>
                );
              })}
            </TableBody>
          </Table>
        )}
        {(data.prev > 0 || data.next > 0) && (
          <div className="flex items-center justify-between border-t border-border px-5 py-3">
            <span className="text-xs text-muted-foreground">
              第 <strong className="font-mono-num text-foreground">{data.page}</strong> 页
            </span>
            <div className="flex items-center gap-2">
              <Button variant="outline" size="xs" disabled={data.prev <= 0} onClick={() => onNavigate(buildURL({ page: data.prev }))}>
                <ChevronLeft className="h-3.5 w-3.5" />
                上一页
              </Button>
              <Button variant="outline" size="xs" disabled={data.next <= 0} onClick={() => onNavigate(buildURL({ page: data.next }))}>
                下一页
                <ChevronRight className="h-3.5 w-3.5" />
              </Button>
            </div>
          </div>
        )}
      </Card>

      <ConfirmDialog
        open={Boolean(closing)}
        title="关闭此订单？"
        description={closing ? `确定要关闭订单 ${closing.out_trade_no}（${closing.trade_no}）吗？关闭后即使买家后续完成转账也不会自动核销。` : ""}
        confirmLabel="确认关闭订单"
        danger
        loading={busy}
        onOpenChange={(open) => !open && setClosing(null)}
        onConfirm={handleClose}
      />
    </div>
  );
}
