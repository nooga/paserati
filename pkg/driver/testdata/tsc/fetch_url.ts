// fetch and Request take a URL.
async function load(base: string, id: number) {
  const url = new URL(`/items/${id}`, base);
  url.searchParams.set("full", "1");
  const res = await fetch(url, { method: "GET" });
  const again = await fetch(new Request(url));
  return res.ok && again.ok;
}
load("http://localhost", 1);
fetch(1);
