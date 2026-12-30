const MAX_LOG_LINES = 300;

function redactSensitiveText(input: string): string {
  let out = input.replace(/ift1\.[A-Za-z0-9._-]+/g, 'ift1.[REDACTED]');
  out = out.replace(/([?&](?:local_token|token|rt|pt|code|exchange|mobile_nonce|auth_key)=)[^&\s]+/gi, '$1[REDACTED]');
  out = out.replace(/(Bearer\s+)[A-Za-z0-9._~+/-]+=*/gi, '$1[REDACTED]');
  return out;
}

class DiagLogStoreImpl {
  private lines: string[] = [];

  log(tag: string, message: string): void {
    const now = new Date();
    const hh = now.getHours().toString().padStart(2, '0');
    const mm = now.getMinutes().toString().padStart(2, '0');
    const ss = now.getSeconds().toString().padStart(2, '0');
    const ms = now.getMilliseconds().toString().padStart(3, '0');
    const clean = redactSensitiveText(message.replace(/[\r\n]+/g, ' ').trim());
    if (clean.length === 0) {
      return;
    }
    this.lines.push(`[${hh}:${mm}:${ss}.${ms}] [${tag}] ${clean}`);
    if (this.lines.length > MAX_LOG_LINES) {
      this.lines.splice(0, this.lines.length - MAX_LOG_LINES);
    }
  }

  getAppLogsText(): string {
    return this.lines.join('\n');
  }

  clear(): void {
    this.lines = [];
  }
}

export const DiagLogStore = new DiagLogStoreImpl();
