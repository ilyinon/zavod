import { describe, expect, it } from "vitest";
import { acceptSequence } from "./api";

describe("SSE cursor", () => {
  it("accepts new events and ignores duplicate or older sequences", () => {
    expect(acceptSequence(10, 11)).toBe(11);
    expect(acceptSequence(11, 11)).toBe(11);
    expect(acceptSequence(11, 9)).toBe(11);
  });
});
