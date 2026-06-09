import { defineStore } from "pinia";
import { computed, ref } from "vue";
import { TciApiClient, normalizeBaseURL } from "../api/client";

const serverKey = "tci.serverUrl";
const tokenKey = "tci.token";
const usernameKey = "tci.username";

export const useSessionStore = defineStore("session", () => {
  const serverUrl = ref(localStorage.getItem(serverKey) || "http://127.0.0.1:8080");
  const token = ref(localStorage.getItem(tokenKey) || "");
  const username = ref(localStorage.getItem(usernameKey) || "");
  const connected = ref(false);

  const api = computed(() => new TciApiClient(serverUrl.value, token.value || undefined));
  const isAuthenticated = computed(() => token.value !== "");

  function saveServerUrl(value: string): void {
    serverUrl.value = normalizeBaseURL(value);
    localStorage.setItem(serverKey, serverUrl.value);
  }

  async function testConnection(): Promise<boolean> {
    connected.value = await api.value.health();
    return connected.value;
  }

  async function login(name: string, password: string): Promise<void> {
    const response = await api.value.login(name, password);
    token.value = response.token;
    username.value = response.username;
    localStorage.setItem(tokenKey, token.value);
    localStorage.setItem(usernameKey, username.value);
  }

  function logout(): void {
    token.value = "";
    username.value = "";
    localStorage.removeItem(tokenKey);
    localStorage.removeItem(usernameKey);
  }

  return {
    serverUrl,
    token,
    username,
    connected,
    api,
    isAuthenticated,
    saveServerUrl,
    testConnection,
    login,
    logout
  };
});
