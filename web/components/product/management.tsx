"use client";
import { useI18n } from "@/components/i18n";
import { canReadResource, canUseInvoiceWorkspace } from "@/lib/navigation";
import { DataExportsScreen } from "./data-exports";
import { OperatorCalls } from "./operator-calls";
import { SupplierQualityScreen } from "./supplier-quality";
import { FinancialReportScreen } from "./financial-report";
import { TakeoversScreen } from "./takeovers";
import { OperatorOverview } from "./operator-overview";
import { OperatorWorkflowScreen } from "./operator-workflows";
import { OperationKeysScreen } from "./operation-keys";
import { PartnerKeysScreen } from "./partner-keys";
import { StockScreen, SalesSettings } from "./atg-inventory";
import { OperatorOrders, ReceiptExceptions, StaffPayouts } from "./atg-finance";
import { PolicyEditor, MarketingRecords } from "./atg-marketing";
import { useProduct } from "./context";
import { Empty } from "./shared";
export { ResourceScreen } from "./operator-resources";

type PageProps = {operatorID:string;resource:string;record?:string};
export function ManagementPage(props:PageProps) {
  return <ScopedPage key={[props.operatorID,props.resource,["orders","withdrawals","payments","procurement","supplies","calls"].includes(props.resource)?"":props.record].join("/")} {...props}/>;
}

function ScopedPage({operatorID,resource,record}:PageProps) {
  const {session}=useProduct();
  const {t}=useI18n();
  const workspace=session?.kind==="staff"?session.workspaces.find(w=>w.operator.id===operatorID):undefined;
  if(!canReadResource(workspace,resource) && !(resource==="invoices" && canUseInvoiceWorkspace(workspace))) {
    return <Empty title={t("没有查看权限")}>{t("此页面需要当前经营方明确授予相应权限。")}</Empty>;
  }
  const transition=workspace?.transition?.state;
  switch(resource){
    case "overview": return <OperatorOverview operatorID={operatorID}/>;
    case "calls": return <OperatorCalls operatorID={operatorID}/>;
    case "supplier-quality": return <SupplierQualityScreen operatorID={operatorID}/>;
    case "reports": return <FinancialReportScreen operatorID={operatorID}/>;
    case "exports": return <DataExportsScreen operatorID={operatorID}/>;
    case "takeovers": return <TakeoversScreen operatorID={operatorID}/>;
    case "operation-keys": return <OperationKeysScreen operatorID={operatorID} />;
    case "partner-keys": return <PartnerKeysScreen operatorID={operatorID}/>;
    case "sales": return <SalesSettings operatorID={operatorID} readOnly={!!transition}/>;
    case "procurement": case "supplies": return <StockScreen operatorID={operatorID} inbound={resource==="procurement"}/>;
    case "payments": return <ReceiptExceptions operatorID={operatorID}/>;
    case "orders": return <OperatorOrders operatorID={operatorID} finance={canReadResource(workspace,"payments") && transition!=="completed"}/>;
    case "withdrawals": return <StaffPayouts operatorID={operatorID} readOnly={transition==="completed"}/>;
    case "marketing": return <PolicyEditor operatorID={operatorID} readOnly={!!transition}/>;
    case "activities": case "commissions": case "gifts": return <MarketingRecords operatorID={operatorID} resource={resource} readOnly={!!transition}/>;
    default:return <OperatorWorkflowScreen operatorID={operatorID} resource={resource} record={record}/>;
  }
}
