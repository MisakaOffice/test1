import { flushPromises, mount } from "@vue/test-utils";
import { describe, expect, it, vi } from "vitest";
import LoginView from "../src/pages/LoginView.vue";

const mocks = vi.hoisted(() => ({
  login: vi.fn(),
  saveServerUrl: vi.fn(),
  testConnection: vi.fn(),
  push: vi.fn()
}));

vi.mock("../src/stores/session", () => ({
  useSessionStore: () => ({
    serverUrl: "http://127.0.0.1:8080",
    login: mocks.login,
    saveServerUrl: mocks.saveServerUrl,
    testConnection: mocks.testConnection
  })
}));

vi.mock("vue-router", () => ({
  useRouter: () => ({
    push: mocks.push
  })
}));

const stubs = {
  "a-card": { template: "<section><slot /></section>" },
  "a-form": { template: "<form><slot /></form>" },
  "a-form-item": { template: "<div><slot /></div>" },
  "a-space": { template: "<div><slot /></div>" },
  "a-tag": { template: "<span><slot /></span>" },
  "a-alert": { props: ["message"], template: "<div>{{ message }}</div>" },
  "a-input": { props: ["value"], template: "<input :value=\"value\" />" },
  "a-input-password": { props: ["value"], template: "<input :value=\"value\" type=\"password\" />" },
  "a-button": {
    props: ["htmlType"],
    emits: ["click"],
    template: "<button :type=\"htmlType || 'button'\" @click=\"$emit('click', $event)\"><slot /></button>"
  }
};

describe("LoginView", () => {
  it("starts login when the login button is clicked", async () => {
    mocks.login.mockResolvedValue(undefined);
    mocks.push.mockResolvedValue(undefined);

    const wrapper = mount(LoginView, {
      global: { stubs }
    });

    const loginButton = wrapper.findAll("button").find((button) => button.text() === "登录");
    expect(loginButton).toBeTruthy();

    await loginButton!.trigger("click");
    await flushPromises();

    expect(mocks.saveServerUrl).toHaveBeenCalledWith("http://127.0.0.1:8080");
    expect(mocks.login).toHaveBeenCalledWith("admin", "admin123");
    expect(mocks.push).toHaveBeenCalledWith("/app/dashboard");
  });
});
