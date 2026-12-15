import { useQuery } from "@tanstack/react-query";
import { CircleAlert } from "lucide-react";
import { useState } from "react";
import { EmptyCard } from "@/components/empty-state";
import { Skeleton } from "@/components/ui/skeleton";
import { ToggleGroup, ToggleGroupItem } from "@/components/ui/toggle-group";
import { type Dashboard, dashboardViewQueryOptions } from "@/features/dashboards";
import { describeError } from "@/lib/api";
import { DashboardView, type Picked } from "./dashboard-view";

// DashboardPreview shows a dashboard as Home will, to the builder: the
// server fills in their $me variables and finds their inputs' defaults.
// A draft is shown by default, and a published dashboard that has one can
// switch between the two, so a layout can be fixed without publishing it.
export function DashboardPreview({ dashboard }: Readonly<{ dashboard: Dashboard }>) {
  const both = Boolean(dashboard.draft && dashboard.published);
  const [choice, setChoice] = useState<"draft" | "published">("draft");
  const draft = both ? choice === "draft" : Boolean(dashboard.draft);
  return (
    <div className="grid gap-4">
      {both && (
        <ToggleGroup
          type="single"
          variant="outline"
          spacing={0}
          value={choice}
          onValueChange={(next) => {
            if (next === "draft" || next === "published") setChoice(next);
          }}
          aria-label="Version"
          className="w-fit"
        >
          <ToggleGroupItem value="draft">Draft</ToggleGroupItem>
          <ToggleGroupItem value="published">Published</ToggleGroupItem>
        </ToggleGroup>
      )}
      {/* Keyed so what was picked in one version doesn't carry into the other. */}
      <PreviewView
        key={draft ? "draft" : "published"}
        identifier={dashboard.identifier}
        draft={draft}
      />
    </div>
  );
}

// What they pick in the input bar stays with the preview, not in the URL.
function PreviewView({ identifier, draft }: Readonly<{ identifier: string; draft: boolean }>) {
  const { data: view, error } = useQuery(dashboardViewQueryOptions(identifier, draft));
  const [picked, setPicked] = useState<Picked>({});
  return error ? (
    <EmptyCard
      icon={<CircleAlert />}
      title={describeError(error).title}
      description={describeError(error).detail}
    />
  ) : view ? (
    <DashboardView
      view={view}
      picked={picked}
      onPick={(patch) => setPicked((prev) => ({ ...prev, ...patch }))}
      draft={draft}
    />
  ) : (
    <Skeleton className="h-16" aria-hidden />
  );
}
