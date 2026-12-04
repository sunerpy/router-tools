import { EFFECT, REASON } from "./guideText";

describe("guided-flow texts", () => {
  it("discloses that soft persistence saves the router's private host key", () => {
    expect(EFFECT.host_key_save).toContain("私钥");
    expect(EFFECT.host_key_save).toContain("/data/auto_ssh");
  });

  it("explains a missing saved host key as repairable by an install", () => {
    expect(REASON.soft_key_drift).toContain("重新安装");
  });
});
