import { describe, expect, it } from "vite-plus/test";
import { describeRollup, propertySource, rollupOp, sourceTiming } from "./api";

describe("rollups", () => {
  it("says what each op works out", () => {
    expect(describeRollup({ query: { blueprint: "tag" } })).toBe("count of tag");
    expect(describeRollup({ query: { blueprint: "release" }, max: "releasedAt" })).toBe(
      "max releasedAt of release",
    );
    expect(
      describeRollup({
        query: { blueprint: "release" },
        latest: "shipsArtifact",
        by: "releasedAt",
      }),
    ).toBe("latest shipsArtifact by releasedAt of release");
    expect(
      rollupOp({ query: { blueprint: "repository" }, share: { property: "readiness" } }),
    ).toEqual({
      op: "share",
    });
  });

  it("names rollups as their source", () => {
    expect(
      propertySource({
        identifier: "n",
        title: "N",
        type: "integer",
        rollup: { query: { blueprint: "tag" } },
      }),
    ).toBe("rollup");
  });
});

describe("computes", () => {
  it("says when one is worked out after each sync", () => {
    const compute = {
      identifier: "n",
      title: "N",
      type: "boolean" as const,
      compute: ".c != null",
    };
    expect(sourceTiming({ ...compute, afterSync: true })).toBe("Worked out after each sync");
    expect(sourceTiming(compute)).toBeUndefined();
  });
});
