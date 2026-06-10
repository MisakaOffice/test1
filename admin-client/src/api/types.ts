export interface LoginResponse {
  token: string;
  username: string;
}

export interface Dashboard {
  online_terminals: number;
  running_tasks: number;
  failed_tasks: number;
  image_count: number;
}

export interface CommandResponse {
  task_id: number;
  target_count: number;
}

export interface Terminal {
  id: number;
  name: string;
  mac: string;
  ip: string;
  hostname: string;
  boot_mode: string;
  agent_mode: string;
  cpu: string;
  memory: number;
  disk_size: number;
  status: string;
  last_seen_at: string;
}

export interface Image {
  id: number;
  name: string;
  os_type: string;
  description: string;
  created_at: string;
}

export interface ImageVersion {
  id: number;
  image_id: number;
  version: string;
  format: string;
  file_path: string;
  virtual_size: number;
  actual_size: number;
  sha256: string;
  boot_modes: string;
  partition_table: string;
  status: string;
  created_at: string;
}

export interface SystemTemplate {
  id: number;
  name: string;
  os_type: string;
  image_version_id: number;
  required_boot_mode: string;
  min_memory: number;
  min_disk: number;
  requires_tpm: boolean;
  requires_secure_boot: boolean;
  description: string;
  created_at: string;
}

export interface TaskTarget {
  id: number;
  task_id: number;
  terminal_id: number;
  terminal_name: string;
  terminal_ip: string;
  type: string;
  status: string;
  progress: number;
  stage: string;
  error_code: string;
  error_message: string;
  updated_at: string;
}

export interface Settings {
  listen_addr?: string;
  image_repository?: string;
  pxe_root?: string;
  download_concurrency?: string;
  [key: string]: string | undefined;
}
