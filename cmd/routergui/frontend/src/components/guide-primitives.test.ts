import { mount } from "@vue/test-utils";
import CredentialState from "./CredentialState.vue";
import DeviceSelector from "./DeviceSelector.vue";
import PlanStepList from "./PlanStepList.vue";
import StatusBadge from "./StatusBadge.vue";
import type { CatalogEntry, GuideStep, GuideStepResult, Profile } from "../services/api";

const profile = (firmware: string): Profile => ({
  id: `xiaomi-rd08-${firmware}`,
  model_id: "xiaomi-rd08",
  vendor: "Xiaomi",
  model: "BE6500 Pro",
  hardware: "RD08",
  firmware,
  capabilities: [],
});

const catalog: CatalogEntry[] = [
  {
    model_id: "xiaomi-rd08",
    vendor: "Xiaomi",
    model: "BE6500 Pro",
    hardware: "RD08",
    profiles: [profile("1.1.96"), profile("1.1.97")],
  },
];

describe("DeviceSelector", () => {
  it("offers automatic detection or one exact firmware of a model", async () => {
    const wrapper = mount(DeviceSelector, { props: { catalog, modelValue: "auto", id: "device" } });
    const model = wrapper.find<HTMLSelectElement>("#device-model");
    expect(model.findAll("option").map((option) => option.text())).toEqual([
      "自动识别",
      "Xiaomi BE6500 Pro（RD08）",
    ]);
    expect(wrapper.find<HTMLSelectElement>("#device-firmware").element.disabled).toBe(true);

    await model.setValue("xiaomi-rd08");
    expect(wrapper.emitted("update:modelValue")!.at(-1)).toEqual(["xiaomi-rd08-1.1.96"]);
    await wrapper.setProps({ modelValue: "xiaomi-rd08-1.1.96" });
    await wrapper.find("#device-firmware").setValue("xiaomi-rd08-1.1.97");
    expect(wrapper.emitted("update:modelValue")!.at(-1)).toEqual(["xiaomi-rd08-1.1.97"]);
    await wrapper.setProps({ modelValue: "xiaomi-rd08-1.1.97" });
    await model.setValue("auto");
    expect(wrapper.emitted("update:modelValue")!.at(-1)).toEqual(["auto"]);
  });

  it("shows the stored exact profile as selected", () => {
    const wrapper = mount(DeviceSelector, {
      props: { catalog, modelValue: "xiaomi-rd08-1.1.97", id: "device" },
    });
    expect(wrapper.find<HTMLSelectElement>("#device-model").element.value).toBe("xiaomi-rd08");
    expect(wrapper.find<HTMLSelectElement>("#device-firmware").element.value).toBe(
      "xiaomi-rd08-1.1.97",
    );
  });

  it("links a model error to the model select", () => {
    const wrapper = mount(DeviceSelector, {
      props: { catalog, modelValue: "", id: "device", error: "请选择设备型号" },
    });
    const model = wrapper.find("#device-model");
    expect(model.attributes("aria-invalid")).toBe("true");
    expect(model.attributes("aria-describedby")).toContain("device-model-error");
    expect(wrapper.find("#device-model-error").text()).toBe("请选择设备型号");
  });

  it("flags a stored profile that is no longer registered and keeps it", () => {
    const wrapper = mount(DeviceSelector, {
      props: { catalog, modelValue: "xiaomi-rd08-9.9.9", id: "device" },
    });
    expect(wrapper.text()).toContain("xiaomi-rd08-9.9.9");
    expect(wrapper.text()).toContain("未注册");
    expect(wrapper.emitted("update:modelValue")).toBeUndefined();
  });
});

describe("PlanStepList", () => {
  const steps: GuideStep[] = [
    {
      id: "enable_ssh",
      action: "run",
      reason: "ssh_closed",
      effects: ["nvram_commit", "root_password_change"],
    },
    { id: "backup", action: "skip", reason: "backup_verified" },
    {
      id: "soft_install",
      action: "blocked",
      reason: "soft_uci_drift",
      maintenance: "persist_remove",
    },
  ];

  it("lists each planned step with its action, reason and effects in words", () => {
    const wrapper = mount(PlanStepList, { props: { steps } });
    const rows = wrapper.findAll("ol > li");
    expect(rows).toHaveLength(3);
    expect(rows[0].text()).toContain("开启 SSH");
    expect(rows[0].text()).toContain("将执行");
    expect(rows[0].text()).toContain("NVRAM");
    expect(rows[0].text()).toContain("root 密码改为");
    expect(rows[1].text()).toContain("已满足");
    expect(rows[2].text()).toContain("已阻止");
    expect(rows[2].text()).toContain("移除软固化");
  });

  it("shows each step's result status and the failing step's error", () => {
    const results: GuideStepResult[] = [
      { id: "enable_ssh", action: "run", status: "succeeded" },
      {
        id: "backup",
        action: "run",
        status: "failed",
        error: { code: "BACKUP_INCOMPLETE", message: "short read" },
      },
      { id: "soft_install", action: "not_run", status: "not_run" },
    ];
    const wrapper = mount(PlanStepList, { props: { results } });
    const rows = wrapper.findAll("ol > li");
    expect(rows[0].text()).toContain("成功");
    expect(rows[1].text()).toContain("BACKUP_INCOMPLETE");
    expect(rows[2].text()).toContain("未执行");
  });

  it("states what a succeeded step did instead of the router's state before it", () => {
    const results: GuideStepResult[] = [
      {
        id: "enable_ssh",
        action: "run",
        reason: "ssh_closed",
        status: "succeeded",
        enable: { ssh_verified: true },
      },
      {
        id: "backup",
        action: "run",
        reason: "backup_missing",
        status: "succeeded",
        backup: { output_dir: "C:\\Users\\me\\RouterTools\\backups\\192.168.3.1-abc\\20261213" },
      },
      {
        id: "soft_install",
        action: "run",
        reason: "soft_not_installed",
        status: "succeeded",
        soft: { result: { outcome: "installed", verified: true, host_key_saved: true } },
      },
      {
        id: "reboot_verify",
        action: "run",
        reason: "reboot_selected",
        status: "succeeded",
        reboot: { result: { ssh_verified: true, soft_verified: true } },
      },
    ];
    const rows = mount(PlanStepList, { props: { results } }).findAll("ol > li");
    expect(rows[0].text()).toContain("SSH 已开启");
    expect(rows[0].text()).not.toContain("SSH 端口没有开放");
    expect(rows[1].text()).toContain("已新建托管备份");
    expect(rows[1].text()).toContain("20261213");
    expect(rows[1].text()).not.toContain("还没有");
    expect(rows[2].text()).toContain("已安装软固化");
    expect(rows[2].text()).toContain("主机密钥");
    expect(rows[2].text()).not.toContain("尚未安装");
    expect(rows[3].text()).toContain("重启后");
  });

  it("says an already installed soft persistence was left unchanged", () => {
    const results: GuideStepResult[] = [
      {
        id: "soft_install",
        action: "run",
        reason: "soft_file_drift",
        status: "succeeded",
        soft: { result: { outcome: "already_installed", verified: true, host_key_saved: true } },
      },
    ];
    const row = mount(PlanStepList, { props: { results } }).find("ol > li");
    expect(row.text()).toContain("没有改动");
    expect(row.text()).not.toContain("不一致");
  });

  it("labels the reason of a step that did not succeed as the pre-run detection", () => {
    const results: GuideStepResult[] = [
      { id: "enable_ssh", action: "skip", reason: "root_ssh_verified", status: "skipped" },
      {
        id: "backup",
        action: "run",
        reason: "backup_missing",
        status: "failed",
        error: { code: "BACKUP_INCOMPLETE", message: "short read" },
      },
      { id: "soft_install", action: "not_run", reason: "after_ssh", status: "not_run" },
    ];
    const rows = mount(PlanStepList, { props: { results } }).findAll("ol > li");
    expect(rows[0].text()).toContain("root 已能通过 SSH 登录");
    expect(rows[0].text()).not.toContain("执行前检测");
    expect(rows[1].text()).toContain("执行前检测：还没有通过校验的托管备份");
    expect(rows[2].text()).toContain("执行前检测：");
  });
});

describe("CredentialState", () => {
  it("names the kind and state in words and never a value", () => {
    expect(mount(CredentialState, { props: { kind: "web-admin", state: "saved" } }).text()).toBe(
      "Web 管理密码已保存",
    );
    expect(mount(CredentialState, { props: { kind: "root", state: "rejected" } }).text()).toBe(
      "root 密码已被拒绝",
    );
    expect(mount(CredentialState, { props: { kind: "root", state: "none" } }).text()).toBe(
      "root 密码未保存",
    );
  });
});

describe("StatusBadge", () => {
  it("names a step that never ran", () => {
    expect(mount(StatusBadge, { props: { status: "not_run" } }).text()).toBe("未执行");
  });
});
