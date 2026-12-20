<?php

declare(strict_types=1);

namespace SyncGoPhant\Helper;

/**
 * Chunked upload of one large file: chunks are appended to a guarded file
 * in the data dir at the given offset; the final chunk verifies the sha1 and
 * commits with compare-and-swap. Interrupted uploads resume from the offset
 * the helper reports.
 */
final class UploadOp implements Operation
{
    public function run(Context $c, Params $p, Input $in, Sealer $out): void
    {
        $paths = $c->paths;
        $id = $p->str('id');
        if (preg_match('/^[a-f0-9]{16,64}$/', $id) !== 1) {
            throw new HelperError('protocol', 'invalid upload id');
        }
        $rel = $p->str('path');
        $abs = $paths->safe($rel);
        $offset = $p->int('offset');
        $dir = $paths->data . '/chunks';
        if (!is_dir($dir) && !@mkdir($dir, 0755, true) && !is_dir($dir)) {
            throw new HelperError('io', 'cannot create chunk dir');
        }
        // Clean up stale uploads.
        foreach (Fs::names($dir) as $n) {
            $f = $dir . '/' . $n;
            if (substr($n, -4) === '.php' && @filemtime($f) < time() - 86400) {
                @unlink($f);
            }
        }
        $file = $dir . '/' . $id . '.php';
        $glen = strlen(Sgp::GUARD);
        clearstatcache(true, $file);
        $have = is_file($file) ? (int) filesize($file) - $glen : 0;
        if ($offset === 0 && $have !== 0) {
            @unlink($file);
            $have = 0;
        }
        if ($offset !== $have) {
            $in->drain();
            $out->header(['ok' => false, 'code' => 'offset', 'error' => 'offset mismatch', 'offset' => $have]);
            $out->close();

            return;
        }
        $fh = fopen($file, $offset === 0 ? 'wb' : 'ab');
        if ($fh === false) {
            throw new HelperError('io', 'cannot open chunk file');
        }
        if ($offset === 0) {
            fwrite($fh, Sgp::GUARD);
        }
        while (($chunk = $in->read(1048576)) !== '') {
            if (fwrite($fh, $chunk) !== strlen($chunk)) {
                fclose($fh);
                throw new HelperError('io', 'write failed (disk full?)');
            }
        }
        fclose($fh);
        clearstatcache(true, $file);
        $have = (int) filesize($file) - $glen;
        if (!$p->bool('final')) {
            $out->header(['ok' => true, 'offset' => $have]);
            $out->close();

            return;
        }
        $want = $p->str('sha1');
        $expect = $p->str('expect');
        if ($want === '' || $expect === '') {
            throw new HelperError('protocol', 'missing sha1 or expect');
        }
        $paths->mkdirParents($rel);
        [$tmp, $dst] = Fs::tmpFor($abs);
        $got = $this->copyOut($file, $glen, $tmp, $dst);
        @unlink($file);
        if ($got !== $want) {
            @unlink($tmp);
            throw new HelperError('integrity', 'hash mismatch after upload');
        }
        if ($p->bool('lint') && ($lint = Linter::check($tmp)) !== null) {
            @unlink($tmp);
            $out->header(['ok' => true, 'result' => ['path' => $rel, 'status' => 'lint', 'code' => 'lint', 'error' => $lint]]);
            $out->close();

            return;
        }
        $r = $c->store->commit($rel, $abs, $tmp, $expect, $got);
        $r['path'] = $rel;
        $r['hash'] = $got;
        $out->header(['ok' => true, 'result' => $r]);
        $out->close();
    }

    /**
     * Copies the collected chunks (after the guard) to the temp file and
     * returns their sha1.
     *
     * @param resource $dst
     */
    private function copyOut(string $file, int $glen, string $tmp, $dst): string
    {
        $src = fopen($file, 'rb');
        if ($src === false) {
            fclose($dst);
            @unlink($tmp);
            throw new HelperError('io', 'cannot read chunk file');
        }
        $ctx = hash_init('sha1');
        fseek($src, $glen);
        while (!feof($src)) {
            $chunk = fread($src, 1048576);
            if ($chunk === false || $chunk === '') {
                break;
            }
            hash_update($ctx, $chunk);
            if (fwrite($dst, $chunk) !== strlen($chunk)) {
                fclose($src);
                fclose($dst);
                @unlink($tmp);
                throw new HelperError('io', 'write failed (disk full?)');
            }
        }
        fclose($src);
        fclose($dst);

        return hash_final($ctx);
    }
}
