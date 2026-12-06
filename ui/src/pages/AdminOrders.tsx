import React, { useEffect, useState } from "react";
import {
  ChevronLeft,
  ChevronRight,
  ExternalLink,
  RefreshCw,
  Search,
  X,
  XCircle,
} from "lucide-react";
import { toast } from "sonner";
import { postForm } from "../lib/api";
import type { OrderItem, OrdersData } from "../lib/types";
import { cn } from "../lib/utils";
import { Button } from "../components/ui/button";
import { Card } from "../components/ui/card";
import { Input } from "../components/ui/input";
import { ConfirmDialog, OrderStatusBadge } from "../components/ui/shared";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "../components/ui/table";

export function AdminOrders({
  data,
  adminPath,
  onNavigate,
  onRefresh,
}: {
  data: OrdersData;
  adminPath: string;
  onNavigate: (url: string) => void;
  onRefresh: () => void;
}) {
  const [query, setQuery] = useState(data.query || "");
  const [closingOrder, setClosingOrder] = useState<OrderItem | null>(null);
  const [closingLoading, setClosingLoading] = useState(false);

  useEffect(() => {
    setQuery(data.query || "");
  }, [data.query]);

  const buildURL = (opts: { q?: string; status?: string; page?: number }) => {
    const params = new URLSearchParams();
    const q = opts.q !== undefined ? opts.q : data.query;
    const status = opts.status !== undefined ? opts.status : data.status;
    const page = opts.page !== undefined ? opts.page : 1;
    if (q) params.set("q", q);
    if (status) params.set("status", status);
    if (page > 1) params.set("page", String(page));
    const qs = params.toString();
    return qs ? `${adminPath}/orders?${qs}` : `${adminPath}/orders`;
  };

  const handleSearchSubmit = (e: React.FormEvent) => {
    e.preventDefault();
    onNavigate(buildURL({ q: query.trim(), page: 1 }));
  };

  const handleCloseOrder = async () => {
    if (!closingOrder) return;
    setClosingLoading(true);
    try {
      const res = await postForm(
        `${adminPath}/orders/${encodeURIComponent(closingOrder.trade_no)}/close`,
        { csrf: data.base.csrf }
      );
      if (res.data.ok) {
        toast.success(res.data.message || "订单已关闭");
        setClosingOrder(null);
        onRefresh();
      } else {
        toast.error(res.data.message || "关闭订单失败");
      }
    } catch {
      toast.error("网络异常，请刷新重试");
    } finally {
      setClosingLoading(false);
    }
  };

  return (
    <div className="space-y-5">
      <div className="flex flex-wrap items-center justify-between gap-4">
        <div>
          <h1 className="text-2xl font-bold tracking-tight text-foreground">订单管理</h1>
          <p className="mt-1 text-sm text-muted-foreground">
            按状态筛选或使用商户订单号、网关流水号精准检索
          </p>
        </div>
        <Button variant="outline" size="sm" onClick={onRefresh}>
          <RefreshCw className="h-3.5 w-3.5" />
          <span>刷新列表</span>
        </Button>
      </div>

      {/* Filter & Search Card */}
      <Card className="p-4">
        <div className="flex flex-col gap-3.5 lg:flex-row lg:items-center lg:justify-between">
          <div className="flex flex-wrap items-center gap-1.5">
            {data.status_filters.map((f) => (
              <button
                key={f.value || "all"}
                type="button"
                onClick={() => onNavigate(buildURL({ status: f.value, page: 1 }))}
                className={cn(
                  "rounded-lg px-3 py-1.5 text-xs font-semibold transition cursor-pointer",
                  f.active
                    ? "bg-primary text-primary-foreground shadow-xs shadow-primary/25"
                    : "bg-secondary text-muted-foreground hover:bg-secondary/80 hover:text-foreground"
                )}
              >
                {f.label}
              </button>
            ))}
          </div>

          <form onSubmit={handleSearchSubmit} className="flex w-full items-center gap-2 lg:w-96">
            <div className="relative flex-1">
              <Search className="pointer-events-none absolute top-1/2 left-3 h-3.5 w-3.5 -translate-y-1/2 text-muted-foreground" />
              <Input
                type="search"
                value={query}
                onChange={(e) => setQuery(e.target.value)}
                placeholder="搜索商户单号 / 网关单号 / 商品"
                className="h-8 pr-8 pl-8 text-xs"
              />
              {query && (
                <button
                  type="button"
                  onClick={() => {
                    setQuery("");
                    if (data.query) onNavigate(buildURL({ q: "", page: 1 }));
                  }}
                  className="absolute top-1/2 right-2.5 -translate-y-1/2 text-muted-foreground hover:text-foreground cursor-pointer"
                  aria-label="清除搜索"
                >
                  <X className="h-3.5 w-3.5" />
                </button>
              )}
            </div>
            <Button type="submit" variant="secondary" size="sm">
              查询
            </Button>
          </form>
        </div>
      </Card>

      {/* Orders Table */}
      <Card className="overflow-hidden">
        {data.orders.length === 0 ? (
          <div className="px-6 py-16 text-center">
            <p className="text-sm font-medium text-muted-foreground">没有符合条件的订单</p>
            {(data.query || data.status) && (
              <Button
                variant="outline"
                size="sm"
                className="mt-3"
                onClick={() => onNavigate(`${adminPath}/orders`)}
              >
                重置筛选条件
              </Button>
            )}
          </div>
        ) : (
          <Table>
            <TableHeader>
              <TableRow className="hover:bg-transparent">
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
                const canClose = o.status === "PENDING" || o.status === "READY";
                return (
                  <TableRow key={o.trade_no}>
                    <TableCell className="pl-5">
                      <a
                        href={detailURL}
                        onClick={(e) => {
                          if (e.metaKey || e.ctrlKey || e.shiftKey) return;
                          e.preventDefault();
                          onNavigate(detailURL);
                        }}
                        className="font-mono-num text-xs font-semibold text-primary hover:underline"
                      >
                        {o.out_trade_no}
                      </a>
                      <div className="mt-0.5 font-mono-num text-[11px] text-muted-foreground">
                        {o.trade_no}
                      </div>
                    </TableCell>
                    <TableCell className="max-w-[200px]">
                      <div className="truncate text-xs text-foreground">{o.name || "—"}</div>
                    </TableCell>
                    <TableCell className="whitespace-nowrap">
                      <div className="text-xs font-medium text-foreground">
                        {o.provider_label || "未选方式"}
                      </div>
                      {o.receiver && (
                        <div className="mt-0.5 font-mono-num text-[11px] text-muted-foreground">
                          UID {o.receiver}
                        </div>
                      )}
                    </TableCell>
                    <TableCell className="text-right whitespace-nowrap">
                      {o.has_pay ? (
                        <div className="font-mono-num text-xs font-semibold text-foreground">
                          {o.pay_amount}{" "}
                          <span className="font-normal text-muted-foreground">{o.currency}</span>
                        </div>
                      ) : (
                        <div className="font-mono-num text-xs text-muted-foreground">—</div>
                      )}
                      <div className="mt-0.5 font-mono-num text-[11px] text-muted-foreground">
                        原价 ${o.original}
                      </div>
                    </TableCell>
                    <TableCell className="whitespace-nowrap">
                      <OrderStatusBadge status={o.status} />
                    </TableCell>
                    <TableCell className="font-mono-num text-xs whitespace-nowrap text-muted-foreground">
                      {o.created_short}
                    </TableCell>
                    <TableCell className="pr-5 text-right whitespace-nowrap">
                      <div className="inline-flex items-center gap-1.5">
                        <Button variant="outline" size="xs" onClick={() => onNavigate(detailURL)}>
                          详情
                          <ExternalLink className="h-3 w-3" />
                        </Button>
                        {canClose && (
                          <Button
                            variant="ghost"
                            size="xs"
                            className="text-destructive hover:bg-destructive/10 hover:text-destructive"
                            onClick={() => setClosingOrder(o)}
                          >
                            <XCircle className="h-3.5 w-3.5" />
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
              <Button
                variant="outline"
                size="xs"
                disabled={data.prev <= 0}
                onClick={() => onNavigate(buildURL({ page: data.prev }))}
              >
                <ChevronLeft className="h-3.5 w-3.5" />
                上一页
              </Button>
              <Button
                variant="outline"
                size="xs"
                disabled={data.next <= 0}
                onClick={() => onNavigate(buildURL({ page: data.next }))}
              >
                下一页
                <ChevronRight className="h-3.5 w-3.5" />
              </Button>
            </div>
          </div>
        )}
      </Card>

      <ConfirmDialog
        open={Boolean(closingOrder)}
        title="关闭此订单？"
        description={
          closingOrder
            ? `确定要关闭订单 ${closingOrder.out_trade_no}（${closingOrder.trade_no}）吗？关闭后即使买家后续完成转账也不会自动核销。`
            : ""
        }
        confirmLabel="确认关闭订单"
        danger
        loading={closingLoading}
        onOpenChange={(open) => !open && setClosingOrder(null)}
        onConfirm={handleCloseOrder}
      />
    </div>
  );
}
