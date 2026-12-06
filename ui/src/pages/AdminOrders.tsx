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
import { postForm } from "../lib/api";
import type { OrderItem, OrdersData } from "../lib/types";
import {
  Button,
  Card,
  ConfirmModal,
  Input,
  OrderStatusBadge,
  cn,
  useToast,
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
  onRefresh: () => void;
}) {
  const [query, setQuery] = useState(data.query || "");
  const [closingOrder, setClosingOrder] = useState<OrderItem | null>(null);
  const [closingLoading, setClosingLoading] = useState(false);
  const toast = useToast();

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
        toast.push("success", res.data.message || "订单已关闭");
        setClosingOrder(null);
        onRefresh();
      } else {
        toast.push("error", res.data.message || "关闭订单失败");
      }
    } catch {
      toast.push("error", "网络异常，请刷新重试");
    } finally {
      setClosingLoading(false);
    }
  };

  return (
    <div className="space-y-5">
      {/* Header */}
      <div className="flex flex-wrap items-center justify-between gap-4">
        <div>
          <h1 className="text-2xl font-bold tracking-tight text-slate-900 dark:text-white">
            订单管理
          </h1>
          <p className="mt-1 text-sm text-slate-500 dark:text-slate-400">
            按状态筛选或使用商户订单号、网关流水号、收款账号精准检索
          </p>
        </div>
        <Button variant="outline" size="sm" onClick={onRefresh}>
          <RefreshCw className="h-3.5 w-3.5" />
          <span>刷新列表</span>
        </Button>
      </div>

      {/* Filter & Search Toolbar */}
      <Card className="p-4">
        <div className="flex flex-col gap-3.5 lg:flex-row lg:items-center lg:justify-between">
          {/* Status Filter Pills */}
          <div className="flex flex-wrap items-center gap-1.5">
            {data.status_filters.map((f) => (
              <button
                key={f.value || "all"}
                type="button"
                onClick={() => onNavigate(buildURL({ status: f.value, page: 1 }))}
                className={cn(
                  "rounded-lg px-3 py-1.5 text-xs font-semibold transition cursor-pointer",
                  f.active
                    ? "bg-emerald-600 text-white shadow-xs shadow-emerald-600/20 dark:bg-emerald-500 dark:text-slate-950"
                    : "bg-slate-100 text-slate-600 hover:bg-slate-200/80 hover:text-slate-900 dark:bg-white/6 dark:text-slate-300 dark:hover:bg-white/12 dark:hover:text-white"
                )}
              >
                {f.label}
              </button>
            ))}
          </div>

          {/* Search Form */}
          <form onSubmit={handleSearchSubmit} className="flex w-full items-center gap-2 lg:w-96">
            <div className="relative flex-1">
              <Search className="pointer-events-none absolute top-1/2 left-3 h-4 w-4 -translate-y-1/2 text-slate-400" />
              <Input
                type="search"
                value={query}
                onChange={(e) => setQuery(e.target.value)}
                placeholder="搜索商户订单号 / 网关单号 / 商品名"
                className="h-9 pr-8 pl-9 text-xs"
              />
              {query && (
                <button
                  type="button"
                  onClick={() => {
                    setQuery("");
                    if (data.query) onNavigate(buildURL({ q: "", page: 1 }));
                  }}
                  className="absolute top-1/2 right-2.5 -translate-y-1/2 text-slate-400 hover:text-slate-600 cursor-pointer"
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
            <p className="text-sm font-medium text-slate-600 dark:text-slate-300">
              没有符合条件的订单
            </p>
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
          <div className="overflow-x-auto">
            <table className="w-full text-left text-sm">
              <thead>
                <tr className="border-b border-slate-100 bg-slate-50/70 text-[11px] font-semibold tracking-wider text-slate-500 uppercase dark:border-white/6 dark:bg-white/3 dark:text-slate-400">
                  <th className="px-5 py-3">商户订单号 / 网关单号</th>
                  <th className="px-3 py-3">商品名称</th>
                  <th className="px-3 py-3">渠道与收款号</th>
                  <th className="px-3 py-3 text-right">订单 / 应付</th>
                  <th className="px-3 py-3">状态</th>
                  <th className="px-3 py-3">创建时间</th>
                  <th className="px-5 py-3 text-right">操作</th>
                </tr>
              </thead>
              <tbody className="divide-y divide-slate-100 dark:divide-white/6">
                {data.orders.map((o) => {
                  const detailURL = `${adminPath}/orders/${encodeURIComponent(o.trade_no)}`;
                  const canClose = o.status === "PENDING" || o.status === "READY";
                  return (
                    <tr
                      key={o.trade_no}
                      className="transition-colors hover:bg-slate-50/80 dark:hover:bg-white/4"
                    >
                      <td className="px-5 py-3.5">
                        <a
                          href={detailURL}
                          onClick={(e) => {
                            if (e.metaKey || e.ctrlKey || e.shiftKey) return;
                            e.preventDefault();
                            onNavigate(detailURL);
                          }}
                          className="font-mono-num text-xs font-semibold text-emerald-700 hover:underline dark:text-emerald-400"
                        >
                          {o.out_trade_no}
                        </a>
                        <div className="mt-0.5 font-mono-num text-[11px] text-slate-400">
                          {o.trade_no}
                        </div>
                      </td>
                      <td className="px-3 py-3.5 max-w-[200px]">
                        <div className="truncate text-xs text-slate-700 dark:text-slate-200">
                          {o.name || "—"}
                        </div>
                      </td>
                      <td className="px-3 py-3.5 whitespace-nowrap">
                        <div className="text-xs font-medium text-slate-800 dark:text-slate-200">
                          {o.provider_label || "未选方式"}
                        </div>
                        {o.receiver && (
                          <div className="mt-0.5 font-mono-num text-[11px] text-slate-400">
                            UID {o.receiver}
                          </div>
                        )}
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
                          <div className="font-mono-num text-xs text-slate-400">—</div>
                        )}
                        <div className="mt-0.5 font-mono-num text-[11px] text-slate-400">
                          原价 ${o.original}
                        </div>
                      </td>
                      <td className="px-3 py-3.5 whitespace-nowrap">
                        <OrderStatusBadge status={o.status} />
                      </td>
                      <td className="px-3 py-3.5 font-mono-num text-xs whitespace-nowrap text-slate-500 dark:text-slate-400">
                        {o.created_short}
                      </td>
                      <td className="px-5 py-3.5 text-right whitespace-nowrap">
                        <div className="inline-flex items-center gap-1.5">
                          <Button
                            variant="outline"
                            size="xs"
                            onClick={() => onNavigate(detailURL)}
                          >
                            详情
                            <ExternalLink className="h-3 w-3" />
                          </Button>
                          {canClose && (
                            <Button
                              variant="ghost"
                              size="xs"
                              className="text-rose-600 hover:bg-rose-50 hover:text-rose-700 dark:text-rose-400 dark:hover:bg-rose-500/12"
                              onClick={() => setClosingOrder(o)}
                            >
                              <XCircle className="h-3.5 w-3.5" />
                              关闭
                            </Button>
                          )}
                        </div>
                      </td>
                    </tr>
                  );
                })}
              </tbody>
            </table>
          </div>
        )}

        {/* Pagination */}
        {(data.prev > 0 || data.next > 0) && (
          <div className="flex items-center justify-between border-t border-slate-100 px-5 py-3.5 dark:border-white/6">
            <span className="text-xs text-slate-500 dark:text-slate-400">
              第 <strong className="font-mono-num text-slate-800 dark:text-white">{data.page}</strong> 页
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

      {/* Confirm Close Modal */}
      <ConfirmModal
        open={Boolean(closingOrder)}
        title="关闭此订单？"
        description={
          closingOrder
            ? `确定要关闭订单 ${closingOrder.out_trade_no}（${closingOrder.trade_no}）吗？关闭后，即使买家后续完成转账也不会自动核销。`
            : ""
        }
        confirmLabel="确认关闭订单"
        danger
        loading={closingLoading}
        onCancel={() => setClosingOrder(null)}
        onConfirm={handleCloseOrder}
      />
    </div>
  );
}
