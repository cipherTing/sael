import { cleanup, render, screen } from "@testing-library/react";
import { afterEach, describe, expect, it } from "vitest";
import { ScoreBreakdown } from "./ScoreBreakdown";

afterEach(cleanup);

describe("ScoreBreakdown", () => {
  it("renders matched probability and graded scores with pure Tailwind UI", () => {
    render(
      <ScoreBreakdown
        scores={[
          { question: "cyber_abuse", type: "noul", value: 0.86 },
          { question: "sexual", type: "score", value: 1 },
        ]}
        hits={[{ question: "cyber_abuse", value: 0.86, threshold: 0.5 }]}
        comparisons={[
          { question: "cyber_abuse", value: 0.86, threshold: 0.5, matched: true, record_only: false },
          { question: "sexual", value: 1, threshold: 2, matched: false },
        ]}
      />,
    );

    expect(screen.getByText("网络攻击")).toBeTruthy();
    expect(screen.getByText("86%")).toBeTruthy();
    expect(screen.getByText("其余分数")).toBeTruthy();
  });

  it("renders cached fallback condition cards when no raw scores exist", () => {
    render(
      <ScoreBreakdown
        scores={[]}
        hits={[{ question: "violence", threshold: 0.7, record_only: true }]}
      />,
    );
    expect(screen.getByText("缓存判定，无原始分数")).toBeTruthy();
    expect(screen.getByText("人身伤害")).toBeTruthy();
    expect(screen.getByText("仅记录")).toBeTruthy();
  });
});
