interface SecretsStoreSecret {
  get(): Promise<string>;
}

interface Env {
  LOG_LEVEL?: string;
  API_TOKEN?: SecretsStoreSecret;
}

export default {
  async fetch(request: Request, env: Env): Promise<Response> {
    const url = new URL(request.url);
    let hasApiToken = false;

    if (env.API_TOKEN) {
      const token = await env.API_TOKEN.get();
      hasApiToken = Boolean(token);
    }

    return Response.json({
      ok: true,
      path: url.pathname,
      logLevel: env.LOG_LEVEL ?? "info",
      hasApiToken,
    });
  },
};
