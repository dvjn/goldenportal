import { cn } from "cn";
import { Check, X } from "lucide-react";
import type { ReactNode } from "react";
import { EntitiesLink } from "@/components/catalog/entities-link";
import { EntityLink } from "@/components/catalog/entity-link";
import { ListValue } from "@/components/catalog/list-value";
import { rolledUpAs, useLookupTarget, useRollupTarget } from "@/components/catalog/lookup-target";
import { Markdown } from "@/components/markdown";
import { ScorecardValue } from "@/components/scorecards/scorecard-value";
import { Truncated } from "@/components/truncated";
import { Badge } from "@/components/ui/badge";
import { Progress } from "@/components/ui/progress";
import type { Display, Property } from "@/features/blueprints";
import type { Link } from "@/features/catalog";
import { swatch } from "@/lib/colors";
import {
  formatAbsolute,
  formatDate,
  formatLocalDate,
  formatPercent,
  formatRelative,
  formatSeconds,
} from "@/lib/format";
import { valueLabel } from "./value-label";

type PropertyValueProps = {
  property: Property;
  value: unknown;
  // links are the related entities, for relations.
  links?: Link[];
  // entity is whose value it is, which a scorecard value links to its
  // result on.
  entity?: { blueprint: string; identifier: string };
  // compact fits the value on one table row: long text is cut short, with the
  // whole value on hover, and lists show their first item.
  compact?: boolean;
};

// displayAs is how a property's values look: as its display says, or as its
// type suggests.
export function displayAs(property: Property): NonNullable<Display["as"]> {
  if (property.display?.as) return property.display.as;
  if (property.enum) return "badge";
  switch (property.format) {
    case "uri":
    case "email":
      return "link";
    case "date":
      return "date";
    case "date-time":
      return "relative";
  }
  switch (property.type) {
    case "number":
    case "integer":
      return "number";
    case "boolean":
      return "check";
    case "array":
      return "tags";
    case "object":
      return "json";
  }
  return "text";
}

const numbers = new Intl.NumberFormat("en", { maximumFractionDigits: 2 });

// formatNumber writes a number with its unit, if any.
// isWebUrl reports whether text is an http(s) URL. Values come from sources,
// so anything else, such as a javascript: URL, mustn't become a link.
export function isWebUrl(text: string) {
  try {
    const { protocol } = new URL(text);
    return protocol === "http:" || protocol === "https:";
  } catch {
    return false;
  }
}

export function formatNumber(value: number, unit?: string) {
  if (unit === "%") return formatPercent(value, 100);
  if (unit === "s") return formatSeconds(value);
  // A date's min or max comes in seconds since the epoch: a day as UTC
  // midnight, and an instant, shown where the viewer is.
  if (unit === "date") return formatDate(new Date(value * 1000));
  if (unit === "date-time") return formatLocalDate(new Date(value * 1000));
  return formatExact(value, unit);
}

// formatExact writes a number with its unit as is, with no shortening.
export function formatExact(value: number, unit?: string) {
  const text = numbers.format(value);
  return unit ? `${text} ${unit}` : text;
}

// exactTitle is the hover text for a number formatNumber shortened, so the
// exact value stays within reach.
export function exactTitle(value: number | null | undefined, unit?: string) {
  if (typeof value !== "number") return undefined;
  if (unit === "date-time") return formatAbsolute(new Date(value * 1000));
  if (unit === "%") return `${numbers.format(value)}%`;
  return unit === "s" ? formatExact(value, unit) : undefined;
}

// PropertyValue shows one value the way its property's display says.
export function PropertyValue({
  property,
  value,
  links,
  entity,
  compact = false,
}: PropertyValueProps) {
  // fit cuts text short in a table cell, where it would squeeze the other
  // columns, and elsewhere lets it wrap as wrap says.
  const fit = (text: string, node: ReactNode = text, wrap = "break-words") =>
    compact ? <Truncated title={text}>{node}</Truncated> : <span className={wrap}>{node}</span>;
  if (property.lookup && entity) {
    return (
      <LookupValue
        property={property}
        value={value}
        links={links}
        entity={entity}
        compact={compact}
      />
    );
  }
  if (property.rollup && !property.type) {
    return (
      <RollupValue
        property={property}
        value={value}
        links={links}
        entity={entity}
        compact={compact}
      />
    );
  }
  if (property.scorecard) {
    return (
      <ScorecardValue
        scorecard={property.scorecard}
        value={value}
        entity={entity}
        empty={property.display?.empty}
      />
    );
  }
  if (property.relation) {
    if (!links || links.length === 0) return <EmptyValue label={property.display?.empty} />;
    const target = property.relation;
    return (
      <ListValue
        compact={compact}
        items={links.map((link) => ({
          key: link.identifier,
          title: link.title ?? link.identifier,
          node: link.title ? (
            <EntityLink blueprint={target} identifier={link.identifier}>
              {link.title}
            </EntityLink>
          ) : (
            <span className="font-mono text-xs text-muted-foreground" title="Not ingested yet">
              {link.identifier}
            </span>
          ),
        }))}
        viewAll={
          compact ? (
            entity && <ViewAll entity={entity} tab="relations" />
          ) : (
            <CatalogViewAll blueprint={target} identifiers={links.map((link) => link.identifier)} />
          )
        }
      />
    );
  }
  if (value === undefined || value === null || value === "")
    return <EmptyValue label={property.display?.empty} />;

  const as = displayAs(property);
  const colors = property.display?.colors;

  if (Array.isArray(value)) {
    if (value.length === 0) return <EmptyValue label={property.display?.empty} />;
    const items = value.map((item) =>
      typeof item === "object" ? JSON.stringify(item) : String(item),
    );
    const labels = items.map((item) => valueLabel(item, { property }));
    if (as === "list") {
      return fit(labels.join(", "));
    }
    return (
      <ListValue
        compact={compact}
        items={items.map((item, i) => ({
          key: item,
          title: labels[i],
          node: labels[i],
          tint: swatch(colors?.[item])?.badge,
        }))}
        viewAll={compact && entity && <ViewAll entity={entity} />}
      />
    );
  }
  if (typeof value === "boolean") {
    if (as === "badge") {
      return <ValueBadge value={valueLabel(value)} color={colors?.[String(value)]} />;
    }
    return <BooleanValue value={value} compact={compact} />;
  }
  if (typeof value === "object") {
    return <code className="font-mono text-xs break-all">{JSON.stringify(value)}</code>;
  }
  if (typeof value === "number") {
    const unit = property.display?.unit;
    if (as === "progress") {
      const min = property.minimum ?? 0;
      const max = property.maximum ?? 100;
      const percent = max > min ? ((value - min) / (max - min)) * 100 : 0;
      return (
        <span className="flex min-w-24 items-center gap-2">
          <Progress value={Math.min(100, Math.max(0, percent))} className="h-1.5 flex-1" />
          <span className="text-xs tabular-nums" title={exactTitle(value, unit)}>
            {formatNumber(value, unit)}
          </span>
        </span>
      );
    }
    if (as === "badge")
      return <ValueBadge value={formatNumber(value, unit)} color={colors?.[String(value)]} />;
    return (
      <span className="tabular-nums" title={exactTitle(value, unit)}>
        {formatNumber(value, unit)}
      </span>
    );
  }

  const text = String(value);
  switch (as) {
    case "link":
      return property.format === "email" ? (
        <a href={`mailto:${text}`} className="hover:underline">
          {text}
        </a>
      ) : isWebUrl(text) ? (
        fit(
          text,
          <a href={text} target="_blank" rel="noreferrer" className="hover:underline">
            {text.replace(/^https?:\/\//, "")}
          </a>,
          "break-all",
        )
      ) : (
        fit(text, text, "break-all")
      );
    case "relative":
      return (
        <span className="whitespace-nowrap" title={formatAbsolute(text)}>
          {formatRelative(text)}
        </span>
      );
    case "date":
      return <span className="whitespace-nowrap">{formatDate(text)}</span>;
    case "badge":
      return <ValueBadge value={valueLabel(text, { property })} color={colors?.[text]} />;
    case "code":
      return fit(text, <code className="font-mono text-xs">{text}</code>, "break-all");
  }
  if (property.format === "markdown") {
    return compact ? (
      <div className="line-clamp-2 max-w-80">
        <Markdown>{text}</Markdown>
      </div>
    ) : (
      <Markdown>{text}</Markdown>
    );
  }
  return fit(text);
}

// More counts the items a compact value leaves out, and names them on hover.
// ValueBadge shows a value as a badge, in its color if it has one.
export function ValueBadge({
  value,
  color,
  variant = "secondary",
}: Readonly<{ value: string; color?: string; variant?: "secondary" | "outline" }>) {
  const tint = swatch(color);
  return (
    <Badge
      variant={variant}
      className={cn(
        "font-normal",
        tint?.badge ??
          "in-data-[slot=page-badges]:border-border in-data-[slot=page-badges]:bg-card",
      )}
    >
      {value}
    </Badge>
  );
}

// BooleanValue is a yes or no, with a mark that stands out for yes. In a
// table the mark says it alone, so a column of them scans for the gaps.
export function BooleanValue({ value, compact }: Readonly<{ value: boolean; compact?: boolean }>) {
  const word = valueLabel(value);
  return value ? (
    <span className="flex items-center gap-1" title={compact ? word : undefined}>
      <Check className="size-3.5 text-emerald-600 dark:text-emerald-400" aria-hidden />
      <span className={cn(compact && "sr-only")}>{word}</span>
    </span>
  ) : (
    <span
      className="flex items-center gap-1 text-muted-foreground"
      title={compact ? word : undefined}
    >
      <X className="size-3.5" aria-hidden />
      <span className={cn(compact && "sr-only")}>{word}</span>
    </span>
  );
}

// EmptyValue stands in for a value that isn't there: the label a display
// gives, or else a hyphen, as every missing value shows. title says why on hover.
export function EmptyValue({ label, title }: Readonly<{ label?: string; title?: string }>) {
  if (label) {
    return (
      <span className="text-muted-foreground" title={title}>
        {label}
      </span>
    );
  }
  return (
    <span className="text-muted-foreground" title={title}>
      <span aria-hidden>-</span>
      <span className="sr-only">{title ?? "None"}</span>
    </span>
  );
}

// ViewAll opens the entity a list belongs to, where the list shows whole.
function ViewAll({
  entity,
  tab,
}: Readonly<{ entity: { blueprint: string; identifier: string }; tab?: string }>) {
  return (
    <EntityLink blueprint={entity.blueprint} identifier={entity.identifier} tab={tab}>
      View All
    </EntityLink>
  );
}

// CatalogViewAll opens the catalog showing just the related entities, to
// page through when there are too many to list.
export function CatalogViewAll({
  blueprint,
  identifiers,
}: Readonly<{ blueprint: string; identifiers: string[] }>) {
  return (
    <EntitiesLink
      blueprint={blueprint}
      filter={[{ property: "identifier", op: "in", values: identifiers }]}
    >
      View All
    </EntitiesLink>
  );
}

// RollupValue shows a rolled-up value without a type as the property it
// reads shows it, under the rollup's own title and display.
function RollupValue({ property, ...props }: PropertyValueProps) {
  const target = useRollupTarget(property.rollup);
  return <PropertyValue property={rolledUpAs(property, target)} {...props} />;
}

// LookupValue shows a looked-up value as the property it reads shows it,
// under the lookup's own title and display.
function LookupValue({
  property,
  entity,
  ...props
}: PropertyValueProps & { entity: { blueprint: string; identifier: string } }) {
  const target = useLookupTarget(entity.blueprint, property.lookup);
  const shown: Property = target
    ? {
        ...target,
        ...property,
        type: target.type,
        format: target.format,
        enum: target.enum,
        relation: target.relation,
        many: target.many,
        items: target.items,
        display: { ...target.display, ...property.display },
        lookup: undefined,
      }
    : { ...property, lookup: undefined };
  return <PropertyValue property={shown} entity={entity} {...props} />;
}
