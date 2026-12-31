export default {
  async fetch(request, env, ctx) {
    const url = new URL(request.url);

    if (url.pathname === "/") {
      return env.ASSETS.fetch(request);
    }

    return new Response(JSON.stringify({ message: "Hello from kworkerd!" }), {
      headers: { "content-type": "application/json" },
    });
  },
};
