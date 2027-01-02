// npm does not record the sizes needed for download progress. Use the same
// locked bytes as Core; never run package scripts to determine their sizes.
import { createHash } from 'node:crypto';
import { readFile, writeFile } from 'node:fs/promises';

const dir = 'core/internal/provider';
const { packages } = JSON.parse(await readFile(`${dir}/claude/package-lock.json`));
const sizes = {};
for (const [path, pkg] of Object.entries(packages)) {
    if (!path || pkg.os?.includes('win32') || pkg.libc?.includes('musl')) continue;
    if (!pkg.resolved.startsWith('https://registry.npmjs.org/')) throw Error(path);
    const response = await fetch(pkg.resolved);
    if (!response.ok) throw Error(path);
    const hash = createHash('sha512');
    let size = 0;
    for await (const chunk of response.body) {
        hash.update(chunk);
        size += chunk.length;
    }
    if (`sha512-${hash.digest('base64')}` !== pkg.integrity) throw Error(path);
    sizes[path] = size;
}
await writeFile(`${dir}/sizes.json`, JSON.stringify(sizes, null, 2) + '\n');
