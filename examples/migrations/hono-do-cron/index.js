export class Counter {
  constructor(ctx, env) {
    this.ctx = ctx;
    this.storage = ctx.storage;
  }

  async fetch(request) {
    let count = (await this.storage.get("count")) || 0;
    count += 1;
    await this.storage.put("count", count);
    return new Response(JSON.stringify({ count }), {
      headers: { "content-type": "application/json" },
    });
  }
}

export default {
  async fetch(request, env) {
    const id = env.COUNTER.idFromName("global");
    const stub = env.COUNTER.get(id);
    return stub.fetch(request);
  },

  async scheduled(event, env, ctx) {
    const id = env.COUNTER.idFromName("cron");
    const stub = env.COUNTER.get(id);
    await stub.fetch("https://internal/cron");
  },
};
