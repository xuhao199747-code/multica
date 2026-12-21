export interface BootBeaconWindow {
  __multicaBootReport?: (event: string, detail?: unknown) => void;
  __multicaBootDiagnosticsInstalled?: boolean;
  __multicaBootMarker?: HTMLElement | null;
}
