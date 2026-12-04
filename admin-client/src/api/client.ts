import axios, { type AxiosInstance } from "axios";
import type {
  Dashboard,
  CommandResponse,
  CreateSnapshotInput,
  Image,
  ImageVersion,
  LoginResponse,
  RestoreSnapshotInput,
  RestoreSnapshotResponse,
  Snapshot,
  Settings,
  SystemTemplate,
  TaskTarget,
  Terminal
} from "./types";

export class TciApiClient {
  private readonly http: AxiosInstance;

  constructor(baseURL: string, token?: string) {
    this.http = axios.create({
      baseURL: normalizeBaseURL(baseURL),
      timeout: 8000
    });
    if (token) {
      this.setToken(token);
    }
  }

  setToken(token: string): void {
    this.http.defaults.headers.common.Authorization = `Bearer ${token}`;
  }

  async health(): Promise<boolean> {
    const response = await this.http.get<{ status: string }>("/api/health");
    return response.data.status === "ok";
  }

  async login(username: string, password: string): Promise<LoginResponse> {
    const response = await this.http.post<LoginResponse>("/api/auth/login", { username, password });
    this.setToken(response.data.token);
    return response.data;
  }

  async dashboard(): Promise<Dashboard> {
    return (await this.http.get<Dashboard>("/api/dashboard")).data;
  }

  async terminals(): Promise<Terminal[]> {
    return (await this.http.get<Terminal[]>("/api/terminals")).data;
  }

  async sendTerminalCommand(terminalId: number, type: string, payload: Record<string, unknown> = {}): Promise<number> {
    const response = await this.http.post<CommandResponse>(`/api/terminals/${terminalId}/commands`, {
      type,
      payload
    });
    return response.data.task_id;
  }

  async sendTerminalCommands(
    terminalIds: number[],
    type: string,
    payload: Record<string, unknown> = {}
  ): Promise<CommandResponse> {
    const response = await this.http.post<CommandResponse>("/api/terminals/commands", {
      terminal_ids: terminalIds,
      type,
      payload
    });
    return response.data;
  }

  async images(): Promise<Image[]> {
    return (await this.http.get<Image[]>("/api/images")).data;
  }

  async createImage(payload: Partial<Image> & Record<string, unknown>): Promise<Image> {
    return (await this.http.post<Image>("/api/images", payload)).data;
  }

  async publishImage(imageId: number): Promise<Image> {
    return (await this.http.post<Image>(`/api/images/${imageId}/publish`)).data;
  }

  async imageVersions(): Promise<ImageVersion[]> {
    return (await this.http.get<ImageVersion[]>("/api/image-versions")).data;
  }

  async systemTemplates(): Promise<SystemTemplate[]> {
    return (await this.http.get<SystemTemplate[]>("/api/system-templates")).data;
  }

  async createSystemTemplate(payload: Partial<SystemTemplate>): Promise<SystemTemplate> {
    return (await this.http.post<SystemTemplate>("/api/system-templates", payload)).data;
  }

  async applySystemTemplate(templateId: number, terminalIds: number[]): Promise<number> {
    const response = await this.http.post<{ task_id: number }>(`/api/system-templates/${templateId}/apply`, {
      terminal_ids: terminalIds
    });
    return response.data.task_id;
  }

  async snapshots(): Promise<Snapshot[]> {
    return (await this.http.get<Snapshot[]>("/api/snapshots")).data;
  }

  async createSnapshot(payload: CreateSnapshotInput): Promise<Snapshot> {
    return (await this.http.post<Snapshot>("/api/snapshots", payload)).data;
  }

  async getSnapshot(snapshotId: number): Promise<Snapshot> {
    return (await this.http.get<Snapshot>(`/api/snapshots/${snapshotId}`)).data;
  }

  async publishSnapshot(snapshotId: number): Promise<Snapshot> {
    return (await this.http.post<Snapshot>(`/api/snapshots/${snapshotId}/publish`)).data;
  }

  async restoreSnapshot(snapshotId: number, payload: RestoreSnapshotInput): Promise<RestoreSnapshotResponse> {
    return (
      await this.http.post<RestoreSnapshotResponse>(`/api/snapshots/${snapshotId}/restore`, {
        ...payload,
        materialization_mode: "disk"
      })
    ).data;
  }

  async archiveSnapshot(snapshotId: number): Promise<Snapshot> {
    return (await this.http.post<Snapshot>(`/api/snapshots/${snapshotId}/archive`)).data;
  }

  async tasks(): Promise<TaskTarget[]> {
    return (await this.http.get<TaskTarget[]>("/api/tasks")).data;
  }

  async settings(): Promise<Settings> {
    return (await this.http.get<Settings>("/api/settings")).data;
  }

  async updateSettings(settings: Settings): Promise<Settings> {
    return (await this.http.put<Settings>("/api/settings", settings)).data;
  }
}

export function normalizeBaseURL(baseURL: string): string {
  const trimmed = baseURL.trim().replace(/\/+$/, "");
  if (trimmed === "") {
    return "http://127.0.0.1:8080";
  }
  if (/^https?:\/\//i.test(trimmed)) {
    return trimmed;
  }
  return `http://${trimmed}`;
}
