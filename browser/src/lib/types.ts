// Protocol compatibility is independent of extension and desktop product versions.
export const PROTOCOL = 1;

export type NativeAction = 'configure' | 'status' | 'touch' | 'list' | 'fetch' | 'save' | 'delete' | 'lock' | 'unlock' | 'generate' | 'copy' | 'copy-generated' | 'config-sync-browser' | 'browser-associations';
export interface BrowserAssociations {
  associationStoreId: string;
  associationScope: string;
  associationVaultIds: string[];
  associations: Record<string, boolean>;
}
export interface SyncedBrowserPreferences {
  themeStyle: 'monochrome' | 'onevra';
  theme: 'system' | 'light' | 'dark';
  fontScale: 80 | 90 | 100 | 110 | 120;
  language: 'system' | 'en' | 'zh-CN';
}
export interface NativeRequest {
  protocol: typeof PROTOCOL;
  requestId?: string;
  action: NativeAction;
  vaultId?: string;
  entry?: string;
  contents?: string;
  mode?: 'create' | 'edit';
  destination?: string;
  revision?: string;
  includeEntries?: boolean;
  interactive?: boolean;
  purpose?: 'view' | 'fill' | 'copyPassword' | 'copyUsername' | 'copyOTP';
  field?: 'password' | 'username' | 'otp' | 'custom';
  fieldIndex?: number;
  fieldKey?: string;
  length?: number;
  lowercase?: boolean;
  uppercase?: boolean;
  numbers?: boolean;
  symbols?: boolean;
  excludeAmbiguous?: boolean;
  syncPreferences?: Partial<SyncedBrowserPreferences>;
  syncSpaceId?: string;
  associationScope?: string;
  associationStoreId?: string;
  associationOperationId?: string;
  associationPatch?: Record<string, boolean>;
  associationImport?: Record<string, boolean>;
}
export interface NativeResponse<T = unknown> { protocol: number; requestId?: string; status: 'ok' | 'error'; data?: T; code?: string; message?: string }
/** `key` marks names that look like key files; the fetched entry decides. */
export interface EntryMetadata { path: string; name: string; folder: string; key?: boolean }
export interface KeyInfo { role: 'private' | 'public' | 'certificate' | 'bundle' | 'other'; format?: string; algorithm?: string; size: number }
export interface VaultState { configured: boolean; vaultId: string; vaultName: string; locked: boolean; entries: EntryMetadata[]; entriesVersion?: number; capabilities: string[] }
export type SessionStatus = Pick<VaultState, 'configured' | 'vaultId' | 'vaultName' | 'locked' | 'entriesVersion'> & { associationVersion?: number };
export interface TabContext { id: number; url: string; hostname: string; secure: boolean }
export interface Entry { path: string; title: string; folder: string; matched: boolean; key?: boolean }
export type ShortcutOutcome = 'choose-match' | 'ambiguous_form' | 'filled';
export interface Snapshot extends VaultState { tab?: TabContext; matches: string[]; associationVersion?: number; shortcutOutcome?: ShortcutOutcome }
export interface EntryDocument { contents: string; revision: string; key?: KeyInfo; binary?: boolean; otp?: string; otpSeconds?: number; session?: SessionStatus }
export interface Credentials { password: string; username: string; urls: string[]; otp?: string; notes: string; fields: Array<{ key: string; value: string }> }
export interface GeneratorOptions { length: number; lowercase: boolean; uppercase: boolean; numbers: boolean; symbols: boolean; excludeAmbiguous: boolean }
export interface FillResult { filled: number; associated?: boolean }
export type UIRequest =
  | { action: 'snapshot' }
  | { action: 'status' }
  | { action: 'touch' }
  | { action: 'lock' }
  | { action: 'unlock' }
  | { action: 'fetch'; vaultId: string; entry: string; interactive?: boolean }
  | { action: 'save'; vaultId: string; entry: string; contents: string; mode: 'create' | 'edit'; destination?: string; revision?: string }
  | { action: 'delete'; vaultId: string; entry: string; revision: string }
  | { action: 'fill'; vaultId: string; entry: string; tab: TabContext; remember: boolean }
  | { action: 'associate'; vaultId: string; entry: string; tab: TabContext }
  | { action: 'dissociate'; vaultId: string; entry: string; tab: TabContext }
  | { action: 'generate'; options: GeneratorOptions }
  | { action: 'copy-generated'; contents: string }
  | { action: 'copy'; vaultId: string; entry: string; field: 'password' | 'username' | 'otp' }
  | { action: 'copy'; vaultId: string; entry: string; field: 'custom'; revision: string; fieldIndex: number; fieldKey: string };

export interface Client {
  scope?(): Client;
  request<T>(request: UIRequest): Promise<T>;
  openOptions(): Promise<void>;
  copy(text: string): Promise<void>;
  readonly demo: boolean;
}
