import { contextBridge } from "electron";

contextBridge.exposeInMainWorld("tciDesktop", {
  platform: process.platform
});
