import { expect, it } from "vitest";
import { placeTooltip } from "./tooltipPosition";

it("flips tooltip to the left when pointer is near right viewport edge", () => {
  const [x, y] = placeTooltip(
    { left: 100, top: 50 },
    [280, 100],
    [160, 80],
    [400, 300],
  );
  expect(x).toBeLessThan(280);
  expect(y).toBeGreaterThanOrEqual(12 - 50);
});
