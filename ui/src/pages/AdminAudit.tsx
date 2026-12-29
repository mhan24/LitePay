import { RotateCw } from "kubai-icons-react/line";
import { navClick } from "../lib/api";
import { useT, type MsgKey } from "../lib/i18n";
import type { AuditData } from "../lib/types";
import {
  Badge,
  Button,
  Card,
  EmptyBox,
  PageHeader,
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "../components/ui";

const ACTION_TONE: Record<string, "info" | "success" | "warning" | "secondary"> = {
  retry_notify: "info",
  reconcile_payment: "success",
  historical_scan: "secondary",
  refund_record: "warning",
  dispute_review: "warning",
};

export function AdminAudit({
  data,
  adminPath,
  onNavigate,
  onRefresh,
}: {
  data: AuditData;
  adminPath: string;
  onNavigate: (url: string) => void;
  onRefresh: () => Promise<void>;
}) {
  const t = useT();
  const items = data.items || [];

  return (
    <div className="workspace">
      <PageHeader
        title={t("auditTitle")}
        desc={t("auditDesc")}
        right={
          <Button variant="outline" size="sm" onClick={() => void onRefresh()}>
            <RotateCw size={15} strokeWidth={1.85} trigger="auto" />
            <span>刷新</span>
          </Button>
        }
      />

      <Card className="orders-panel">
        {items.length === 0 ? (
          <EmptyBox text={t("auditEmpty")} className="py-16" />
        ) : (
          <Table>
            <TableHeader>
              <TableRow>
                <TableHead>{t("auditColTime")}</TableHead>
                <TableHead>{t("auditColAction")}</TableHead>
                <TableHead>{t("auditColOrder")}</TableHead>
                <TableHead>{t("auditColActor")}</TableHead>
                <TableHead>{t("auditColDetail")}</TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {items.map((row, i) => {
                const actionKey = `act_${row.action}` as MsgKey;
                const label = t(actionKey) || row.action;
                const href = row.trade_no ? `${adminPath}/orders/${encodeURIComponent(row.trade_no)}` : "";
                return (
                  <TableRow key={`${row.time}-${row.action}-${i}`}>
                    <TableCell className="font-mono-num text-xs whitespace-nowrap text-muted-foreground">{row.time}</TableCell>
                    <TableCell className="whitespace-nowrap">
                      <Badge variant={ACTION_TONE[row.action] || "secondary"}>{label}</Badge>
                    </TableCell>
                    <TableCell className="font-mono-num text-xs whitespace-nowrap">
                      {href ? (
                        <a href={href} onClick={(e) => navClick(e, href, onNavigate)} className="font-semibold text-foreground hover:underline">
                          {row.trade_no}
                        </a>
                      ) : (
                        "—"
                      )}
                    </TableCell>
                    <TableCell className="text-xs whitespace-nowrap">{row.actor || "—"}</TableCell>
                    <TableCell className="text-xs text-muted-foreground">{row.detail || "—"}</TableCell>
                  </TableRow>
                );
              })}
            </TableBody>
          </Table>
        )}
      </Card>
    </div>
  );
}
