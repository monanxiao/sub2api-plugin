"use strict";
const net = require("node:net");
const tls = require("node:tls");
const { Failure } = require("./admin.cjs");

function connected(socket, event) {
  return new Promise((resolve, reject) => {
    const cleanup = () => {
      socket.off(event, ready);
      socket.off("error", fail);
      socket.off("close", closed);
    };
    const ready = () => {
      cleanup();
      resolve(socket);
    };
    const fail = () => {
      cleanup();
      reject(Error("proxy probe failed"));
    };
    const closed = () => fail();
    socket.once(event, ready);
    socket.once("error", fail);
    socket.once("close", closed);
    if (socket.destroyed) fail();
  });
}

// Pause between frames and return over-read bytes to the stream before the next
// SOCKS frame or the target TLS layer consumes them. Headers are strictly bounded.
function receive(socket, lengthOrEnd) {
  return new Promise((resolve, reject) => {
    let buffer = Buffer.alloc(0);
    const cleanup = () => {
      socket.pause();
      socket.off("data", data);
      socket.off("error", fail);
      socket.off("end", fail);
      socket.off("close", fail);
    };
    const fail = () => {
      cleanup();
      reject(Error("proxy probe failed"));
    };
    const data = (chunk) => {
      buffer = Buffer.concat([buffer, chunk]);
      if (buffer.length > 16384) return fail();
      const length =
        typeof lengthOrEnd === "number"
          ? lengthOrEnd
          : (() => {
              const end = buffer.indexOf("\r\n\r\n");
              return end < 0 ? 0 : end + 4;
            })();
      if (!length || buffer.length < length) return;
      cleanup();
      if (buffer.length > length) socket.unshift(buffer.subarray(length));
      resolve(buffer.subarray(0, length));
    };
    socket.on("data", data);
    socket.once("error", fail);
    socket.once("end", fail);
    socket.once("close", fail);
    if (socket.destroyed || socket.readableEnded) return fail();
    socket.resume();
  });
}

async function attempt(proxy, protocol, options) {
  const sockets = new Set();
  let finished = false,
    timer;
  const track = (socket) => {
    socket.on("error", () => {});
    sockets.add(socket);
    if (finished) {
      socket.destroy();
      throw Error("expired proxy probe");
    }
    return socket;
  };
  const tlsOptions = (host) => ({
    rejectUnauthorized: true,
    minVersion: "TLSv1.2",
    ...(options.ca ? { ca: options.ca } : {}),
    ...(!net.isIP(host) ? { servername: host } : {}),
    checkServerIdentity: (_name, cert) => tls.checkServerIdentity(host, cert),
  });
  const work = (async () => {
    const socket =
      protocol === "https"
        ? track(
            tls.connect({
              host: proxy.host,
              port: proxy.port,
              ...tlsOptions(proxy.host),
            }),
          )
        : track(net.connect({ host: proxy.host, port: proxy.port }));
    await connected(socket, protocol === "https" ? "secureConnect" : "connect");
    if (protocol === "socks5") {
      const username = Buffer.from(proxy.username, "utf8"),
        password = Buffer.from(proxy.password, "utf8");
      if (username.length > 255 || password.length > 255) throw Error();
      socket.write(Buffer.from([5, 1, 2]));
      const selected = await receive(socket, 2);
      if (selected[0] !== 5 || selected[1] !== 2) throw Error();
      socket.write(
        Buffer.concat([
          Buffer.from([1, username.length]),
          username,
          Buffer.from([password.length]),
          password,
        ]),
      );
      const auth = await receive(socket, 2);
      if (auth[0] !== 1 || auth[1] !== 0) throw Error();
      const host = Buffer.from(options.targetHost, "ascii"),
        port = Buffer.alloc(2);
      port.writeUInt16BE(options.targetPort);
      socket.write(
        Buffer.concat([Buffer.from([5, 1, 0, 3, host.length]), host, port]),
      );
      const response = await receive(socket, 4);
      if (response[0] !== 5 || response[1] !== 0 || response[2] !== 0)
        throw Error();
      if (response[3] === 1) await receive(socket, 6);
      else if (response[3] === 4) await receive(socket, 18);
      else if (response[3] === 3) {
        const length = (await receive(socket, 1))[0];
        if (!length) throw Error();
        await receive(socket, length + 2);
      } else throw Error();
    } else {
      const authority = `${net.isIP(options.targetHost) === 6 ? `[${options.targetHost}]` : options.targetHost}:${options.targetPort}`;
      const auth = Buffer.from(
        `${proxy.username}:${proxy.password}`,
        "utf8",
      ).toString("base64");
      socket.write(
        `CONNECT ${authority} HTTP/1.1\r\nHost: ${authority}\r\nProxy-Authorization: Basic ${auth}\r\n\r\n`,
      );
      const header = (await receive(socket, "headers")).toString("latin1");
      if (!/^HTTP\/1\.[01] 2[0-9]{2}(?: |\r\n)/u.test(header)) throw Error();
    }
    // A proxy greeting or 200 alone does not prove a working route. Require a
    // CA-verified TLS connection to the fixed login target through this tunnel.
    const target = track(
      tls.connect({ socket, ...tlsOptions(options.targetServername) }),
    );
    await connected(target, "secureConnect");
    if (!target.authorized) throw Error();
    await new Promise((resolve) => {
      const done = () => {
        clearTimeout(grace);
        target.off("close", done);
        resolve();
      };
      const grace = setTimeout(done, 100);
      target.once("close", done);
      target.end();
    });
  })();
  try {
    await Promise.race([
      work,
      new Promise((_, reject) => {
        timer = setTimeout(
          () => reject(Error("proxy probe timeout")),
          options.timeoutMs,
        );
      }),
    ]);
  } finally {
    finished = true;
    clearTimeout(timer);
    for (const socket of [...sockets].reverse()) socket.destroy();
  }
}

async function detectProxyProtocol(proxy, options = {}) {
  const settings = {
    timeoutMs: 3000,
    targetHost: "auth.openai.com",
    targetPort: 443,
    ...options,
  };
  settings.targetServername ||= settings.targetHost;
  if (
    !proxy ||
    typeof proxy.host !== "string" ||
    !proxy.host ||
    /[\s\\/@?#\0]/u.test(proxy.host) ||
    !Number.isInteger(proxy.port) ||
    proxy.port < 1 ||
    proxy.port > 65535 ||
    typeof proxy.username !== "string" ||
    !proxy.username ||
    typeof proxy.password !== "string" ||
    !proxy.password ||
    /[\r\n\0]/u.test(proxy.username + proxy.password) ||
    !Number.isInteger(settings.timeoutMs) ||
    settings.timeoutMs < 20 ||
    settings.timeoutMs > 10000 ||
    !Number.isInteger(settings.targetPort) ||
    settings.targetPort < 1 ||
    settings.targetPort > 65535 ||
    typeof settings.targetHost !== "string" ||
    !/^[a-z0-9.:-]{1,255}$/iu.test(settings.targetHost) ||
    typeof settings.targetServername !== "string" ||
    !/^[a-z0-9.:-]{1,255}$/iu.test(settings.targetServername)
  )
    throw new Failure("proxy_detection_failed", true);
  for (const protocol of ["socks5", "http", "https"]) {
    try {
      await attempt(proxy, protocol, settings);
      return protocol;
    } catch {
      /* Never surface raw responses or proxy authentication details. */
    }
  }
  throw new Failure("proxy_detection_failed", true);
}
module.exports = { detectProxyProtocol };
