import { lazy } from "react";
import { ConsoleRouter, type ConsolePages } from "@/layout/ConsoleRouter";

const pages: ConsolePages = {
  DashboardPage: lazy(() => import("@/features/dashboard/DashboardPage")),
  RecordsPage: lazy(() => import("@/features/records/RecordsPage")),
  ControlsPage: lazy(() => import("@/features/controls/ControlsPage")),
  ScenesPage: lazy(() => import("@/features/scenes/ScenesPage")),
  ReviewAPIPage: lazy(() => import("@/features/review-api/ReviewAPIPage")),
  SettingsPage: lazy(() => import("@/features/settings/SettingsPage")),
};

export default function App() {
  return <ConsoleRouter pages={pages} />;
}
