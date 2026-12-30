import { execFile, spawn, type ChildProcess } from "node:child_process";
import { chmod, mkdir, mkdtemp, readFile, rm, writeFile } from "node:fs/promises";
import { createServer, type AddressInfo } from "node:net";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { setTimeout as sleep } from "node:timers/promises";
import { promisify } from "node:util";

const run = promisify(execFile);
const repo = join(import.meta.dirname, "../..");

/** One scene of the scripted model, see core/cmd/core-dev/script.go. */
export type Scene = { when: string; steps: object[] };

/**
 * The real Core, Gateway and Host in a directory of their own. Only what costs an
 * account is a stand-in: provider sign-in and models, GitHub and Boat.
 */
export async function startReal(scenes: Scene[]) {
  // Short, because sockets have a limit for their path.
  const dir = await mkdtemp(join(tmpdir(), "real-"));
  const [bin, stubs, home] = [join(dir, "bin"), join(dir, "stubs"), join(dir, "home")];
  for (const name of [bin, stubs, home, join(dir, "core"), join(dir, "gateway")]) await mkdir(name, { mode: 0o700 });
  await writeFile(join(dir, "play.json"), JSON.stringify(scenes));
  await run("go", ["build", "-o", bin, "./core/cmd/core-dev", "./gateway/cmd/gateway"], { cwd: repo });
  const platform = (await run("go", ["env", "GOOS", "GOARCH"])).stdout.trim().replace("\n", "-");
  const releases = join(dir, "hosts");
  await run("go", ["run", "./deploy/host", "-version", "v0.0.1", "-out", releases, "-platforms", platform], { cwd: repo });

  const [inbound, address] = await Promise.all([freeAddress(), freeAddress()]);
  const origin = "http://" + address;
  const running = new Set<ChildProcess>();
  function start(name: string, args: string[]) {
    const child = spawn(join(bin, name), args, { stdio: ["ignore", "ignore", "inherit"] });
    running.add(child);
    child.on("exit", () => running.delete(child));
    return child;
  }
  const client = join(dir, "client.sock");
  const startCore = () =>
    start("core-dev", [
      ...["-state", join(dir, "core"), "-client", client, "-inbound", inbound],
      ...["-machine-origin", "http://" + inbound, "-host-releases", releases],
      ...["-stand-ins", "-script", join(dir, "play.json")],
    ]);
  let core = startCore();
  start("gateway", [
    ...["-listen", address, "-origin", origin, "-core", client],
    ...["-state", join(dir, "gateway"), "-web", join(repo, "web/dist")],
  ]);

  // The installer runs as it is, but must not touch the services of this computer.
  // Host asks the login shell for its environment, so that sets the home directory.
  await writeFile(join(stubs, "id"), "#!/bin/sh\necho 501\n");
  await writeFile(join(stubs, "systemctl"), supervisor);
  await writeFile(join(stubs, "loginctl"), "#!/bin/sh\necho yes\n"); // Services outlive the login already.
  await writeFile(join(stubs, "shell"), `#!/bin/sh\nexport HOME="${home}"\nexec /bin/sh "$@"\n`);
  for (const name of ["id", "systemctl", "loginctl", "shell"]) await chmod(join(stubs, name), 0o700);
  const own = { PATH: stubs + ":" + process.env.PATH, HOME: home, XDG_CONFIG_HOME: join(home, ".config"), SHELL: join(stubs, "shell") };

  return {
    origin,
    /** What an administrator sends to a new user. */
    async pairingLink() {
      for (let tries = 50; ; tries--) {
        try {
          const { stdout } = await run(join(bin, "gateway"), ["pair", "-state", join(dir, "gateway")]);
          return /https?:\S+/.exec(stdout)![0];
        } catch (error) {
          if (!tries) throw error;
          await sleep(100);
        }
      }
    },
    /** Runs the command from "Connect machine", as its user would in a terminal. */
    install: (command: string) => run("/bin/sh", ["-c", command], { env: own, cwd: home, timeout: 30_000 }),
    /** Stops Core without a warning and starts it again. */
    async crash() {
      const gone = new Promise((resolve) => core.once("exit", resolve));
      core.kill("SIGKILL");
      await gone;
      core = startCore();
    },
    async stop() {
      const host = Number(await readFile(join(home, "host.pid"), "utf8").catch(() => 0));
      if (host && alive(host)) process.kill(host);
      await Promise.all(
        [...running].map((child) => {
          const gone = new Promise((resolve) => child.once("exit", resolve));
          child.kill();
          return gone;
        }),
      );
      while (host && alive(host)) await sleep(50);
      await rm(dir, { recursive: true, force: true, maxRetries: 5, retryDelay: 100 });
    },
  };
}

function alive(pid: number) {
  try {
    return process.kill(pid, 0);
  } catch {
    return false;
  }
}

/** Starts and stops the one service that the installer writes. */
const supervisor = `#!/bin/sh
pid=$(cat "$HOME/host.pid" 2>/dev/null)
case " $* " in
  *" enable "*)
    program=$(sed -n 's/^ExecStart=//p' "$XDG_CONFIG_HOME/systemd/user/projects-host-projects.service")
    nohup $program >"$HOME/host.log" 2>&1 </dev/null &
    echo $! >"$HOME/host.pid" ;;
  *" stop "*) [ -z "$pid" ] || kill "$pid" ;;
  *" is-active "*) [ -n "$pid" ] && kill -0 "$pid" 2>/dev/null ;;
esac
`;

async function freeAddress() {
  const server = createServer();
  await new Promise<void>((resolve) => server.listen(0, "127.0.0.1", resolve));
  const { port } = server.address() as AddressInfo;
  await new Promise((resolve) => server.close(resolve));
  return "127.0.0.1:" + port;
}
