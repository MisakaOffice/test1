import type { CloudOSDiscovery } from "../contracts/types";

export const fixtureDiscovery: CloudOSDiscovery = {
  systems: [
    {
      id: "fixture-windows",
      name: "Windows 10 (fixture)",
      osType: "windows",
      bootMode: "uefi",
      version: "fixture",
      snapshotId: "fixture-snapshot",
      ready: false
    }
  ],
  snapshots: [
    {
      id: "fixture-snapshot",
      name: "Fixture snapshot",
      status: "published",
      createdAt: "2026-01-01T00:00:00Z",
      sizeBytes: 0,
      sha256: "fixture"
    }
  ],
  targetDisks: [
    {
      path: "/dev/fixture",
      model: "Fixture disk",
      serial: "fixture",
      sizeBytes: 0,
      systemDisk: true
    }
  ]
};
