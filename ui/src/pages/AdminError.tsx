import React from "react";
import { AlertCircle, ArrowLeft, LayoutDashboard } from "lucide-react";
import type { AdminErrorData } from "../lib/types";
import { Button, Card } from "../components/ui";

export function AdminError({
  data,
  adminPath,
  onNavigate,
}: {
  data: AdminErrorData;
  adminPath: string;
  onNavigate: (url: string) => void;
}) {
  return (
    <div className="mx-auto max-w-lg py-12">
      <Card className="p-7 text-center">
        <div className="mx-auto mb-4 flex h-12 w-12 items-center justify-center rounded-2xl bg-rose-50 text-rose-600 dark:bg-rose-500/12 dark:text-rose-400">
          <AlertCircle className="h-6 w-6" />
        </div>
        <h1 className="text-lg font-bold text-slate-900 dark:text-white">
          {data.base.title || "未能读取页面数据"}
        </h1>
        <p className="mt-2 text-sm leading-relaxed text-slate-500 dark:text-slate-400">
          {data.error}
        </p>
        <div className="mt-6 flex items-center justify-center gap-3">
          <Button variant="outline" size="sm" onClick={() => onNavigate(`${adminPath}/orders`)}>
            <ArrowLeft className="h-3.5 w-3.5" />
            <span>返回订单列表</span>
          </Button>
          <Button variant="primary" size="sm" onClick={() => onNavigate(adminPath)}>
            <LayoutDashboard className="h-3.5 w-3.5" />
            <span>回到收款概览</span>
          </Button>
        </div>
      </Card>
    </div>
  );
}
