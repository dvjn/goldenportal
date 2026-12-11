import { Link } from "@tanstack/react-router";
import { TriangleAlert } from "lucide-react";
import type { ReactNode } from "react";
import { CardSection } from "@/components/card-sections";
import { Code } from "@/components/code";
import { Detail, DetailList } from "@/components/detail-list";
import { Badge } from "@/components/ui/badge";
import type { EmptyProperty, Property, Source } from "@/features/blueprints";

// SourceView shows how one source makes entities: its filter and the
// expression behind each field, titled by the blueprint's properties.
// empty marks the expressions that gave no entity a value.
export function SourceView({
  source,
  properties,
  title,
  icon,
  action,
  empty = [],
  children,
}: Readonly<{
  source: Source;
  properties: Property[];
  title?: string;
  icon?: ReactNode;
  action?: ReactNode;
  empty?: EmptyProperty[];
  children?: ReactNode;
}>) {
  const rows: [string, string | undefined, boolean?][] = [
    ["Filter", source.filter],
    ["Identifier", source.entity.identifier],
    ["Title", source.entity.title],
    ...source.entity.properties.map((field): [string, string, boolean] => [
      properties.find((p) => p.identifier === field.identifier)?.title ?? field.identifier,
      field.expression,
      empty.some((e) => e.property === field.identifier && e.expression === field.expression),
    ]),
  ];

  return (
    <CardSection
      action={action}
      heading={
        <>
          {icon}
          <Link
            to="/connections/$identifier"
            params={{ identifier: source.connection }}
            className="min-w-0 truncate hover:underline"
          >
            {title ?? source.connection}
          </Link>
          <span className="text-muted-foreground" aria-hidden>
            ·
          </span>
          <code className="font-mono text-muted-foreground">{source.resource}</code>
        </>
      }
    >
      {children}
      <DetailList>
        {rows
          .filter(([, value]) => value)
          .map(([label, value, isEmpty]) => (
            <Detail key={label} label={label}>
              <Code>{value}</Code>
              {isEmpty && <EmptyMark />}
            </Detail>
          ))}
      </DetailList>
    </CardSection>
  );
}

// EmptyMark flags an expression that gave no entity a value, which usually
// means it reads a field the items don't have.
function EmptyMark() {
  return (
    <Badge variant="warning">
      <TriangleAlert aria-hidden />
      Empty on Every Entity
    </Badge>
  );
}
