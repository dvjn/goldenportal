import { useQuery, useQueryClient } from "@tanstack/react-query";
import {
  type BlueprintSpec,
  blueprints,
  type Property,
  type Rollup,
  rollupOp,
} from "@/features/blueprints";

// useLookupTarget finds the property a lookup reads, by following its path
// through the blueprints its relations lead to, so the value shows the way
// it does on its own entity.
export function useLookupTarget(blueprint: string | undefined, lookup: string | undefined) {
  const client = useQueryClient();
  return useQuery({
    queryKey: ["catalog", "lookup-target", blueprint, lookup],
    enabled: Boolean(blueprint && lookup),
    staleTime: 60_000,
    queryFn: async (): Promise<Property | null> => {
      let current = blueprint;
      const segments = lookup?.split(".") ?? [];
      for (const [i, segment] of segments.entries()) {
        if (!current) return null;
        const spec: BlueprintSpec | undefined = (
          await client.ensureQueryData(blueprints.queries.detail(current))
        ).published?.spec;
        const property = spec?.properties.find((p) => p.identifier === segment);
        if (!property) return null;
        if (i === segments.length - 1) return property;
        current = property.relation;
      }
      return null;
    },
  }).data;
}

// useRollupTarget finds the property a rollup without a type takes its
// type from: what its min, max or latest reads, on the blueprint it
// queries.
export function useRollupTarget(rollup: Rollup | undefined) {
  const { op, path } = rollup ? rollupOp(rollup) : { op: "" };
  const reads = ["min", "max", "latest"].includes(op) ? path : undefined;
  return useLookupTarget(rollup?.query.blueprint, reads);
}

// rolledUpAs is a rollup without a type, typed as the property it reads,
// or as it is when that isn't known. A relation's value is its
// identifiers, which it doesn't link.
export function rolledUpAs(property: Property, target: Property | null | undefined): Property {
  if (!target) return { ...property, rollup: undefined };
  return {
    ...property,
    type: target.relation ? (target.many ? "array" : "string") : target.type,
    format: target.format,
    enum: target.enum,
    items: target.relation ? undefined : target.items,
    display: { ...target.display, ...property.display },
    rollup: undefined,
  };
}
