import type { RouteObject } from "react-router";
import { AccessPage } from "@/pages/AccessPage";
import { ActivityPage } from "@/pages/ActivityPage";
import { AgentPage } from "@/pages/AgentPage";
import { AnomaliesPage } from "@/pages/AnomaliesPage";
import { ApprovalsPage } from "@/pages/ApprovalsPage";
import { AuditPage } from "@/pages/AuditPage";
import { BudgetsPage } from "@/pages/BudgetsPage";
import { FleetPage } from "@/pages/FleetPage";
import { NotFound } from "@/pages/NotFound";
import { PoliciesPage, PolicyPage } from "@/pages/PoliciesPage";
import { RouteError } from "@/pages/RouteError";
import { RunPage } from "@/pages/RunPage";
import { RunsPage } from "@/pages/RunsPage";
import { SimulatePolicyPage } from "@/pages/SimulatePolicyPage";
import { StepsPage } from "@/pages/StepsPage";
import { Layout } from "./Layout";

export const routes: RouteObject[] = [
  {
    element: <Layout />,
    children: [
      {
        errorElement: <RouteError />,
        children: [
          { index: true, element: <FleetPage /> },
          { path: "activity", element: <ActivityPage /> },
          { path: "agents/:namespace/:name", element: <AgentPage /> },
          { path: "runs", element: <RunsPage /> },
          { path: "runs/:namespace/:agent/:run", element: <RunPage /> },
          { path: "steps", element: <StepsPage /> },
          { path: "approvals", element: <ApprovalsPage /> },
          { path: "anomalies", element: <AnomaliesPage /> },
          { path: "access", element: <AccessPage /> },
          { path: "policies", element: <PoliciesPage /> },
          { path: "policies/simulate", element: <SimulatePolicyPage /> },
          { path: "policies/:namespace/:name", element: <PolicyPage /> },
          { path: "policies/:namespace/:name/simulate", element: <SimulatePolicyPage /> },
          { path: "budgets", element: <BudgetsPage /> },
          { path: "audit", element: <AuditPage /> },
          { path: "*", element: <NotFound /> },
        ],
      },
    ],
  },
];
