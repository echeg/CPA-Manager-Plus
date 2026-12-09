declare module '*.module.scss' {
  const classes: Record<string, string>;
  export default classes;
}

// Global constants injected by Vite at build time
declare const __APP_VERSION__: string;
declare const __APP_COMMIT__: string;
declare const __APP_BUILT_AT__: string;
