import { defineConfig } from "@playwright/test";

export default defineConfig({
  testDir: "./e2e",
  fullyParallel: false,
  workers: 1,
  timeout: 45_000,
  use: {
    baseURL: "http://127.0.0.1:8799",
    browserName: "chromium",
    channel: "chrome",
    headless: true,
  },
  webServer: {
    command:
      "go test -c -o ../bin/browser-fixture ../tests/integration && ../bin/browser-fixture __e2e",
    url: "http://127.0.0.1:8799/api/v1/bootstrap",
    reuseExistingServer: false,
    timeout: 60_000,
  },
});
