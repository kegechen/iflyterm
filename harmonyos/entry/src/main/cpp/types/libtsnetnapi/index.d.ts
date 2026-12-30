export const tsnetStart: (
  stateDir: string,
  hostname: string,
  targetAddr: string,
  targetHost: string,
  authKey: string,
  epoch: number
) => Promise<number>;

export const relayStart: (
  stateDir: string,
  relayUrl: string,
  nodeId: string,
  pcFp: string,
  relayToken: string,
  deviceId: string,
  epoch: number
) => Promise<number>;

export const relayPair: (
  stateDir: string,
  relayUrl: string,
  nodeId: string,
  pcFp: string,
  relayToken: string,
  pairCode: string,
  devName: string,
  devModel: string,
  appVer: string,
  needPassport: boolean
) => Promise<string>;

export const relayUpdateToken: (
  relayToken: string,
  nodeId: string,
  stateDir: string,
  epoch: number
) => Promise<boolean>;

export const relaySyncDirectory: (
  stateDir: string,
  dirUrl: string
) => Promise<string>;

export const relayUnbind: (
  relayUrl: string,
  relayToken: string,
  nodeId: string
) => Promise<string>;

export const relayListBindings: (
  relayUrl: string,
  relayToken: string
) => Promise<string>;

export const relaySignedAuthPost: (
  authBaseUrl: string,
  path: string,
  bodyJson: string,
  passport: string
) => Promise<string>;

export const relayParsePassport: (
  token: string,
  stateDir: string,
  relayUrl: string,
  nodeId: string
) => string;

export const relayCancelPair: () => void;

export const relayResetIdentity: (stateDir: string) => Promise<void>;

export const tsnetStop: () => Promise<void>;

export const tsnetLogout: () => Promise<void>;

export const tsnetStatusJson: () => string;

export const tsnetLocalProxyToken: () => string;

export const tsnetLogsText: () => string;

export const tsnetClearLogs: () => void;

export const tsnetUpdateInterfaces: (ifacesJson: string) => void;

export const tsnetNotifyNetworkChange: () => void;

export const tsnetNotifyNetworkChangeEx: (reason: string) => void;

export const tsnetSetP2pMode: (mode: string) => number;

export const tsnetSetForeground: (fg: boolean) => void;
