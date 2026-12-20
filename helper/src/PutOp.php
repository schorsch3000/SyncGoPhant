<?php

declare(strict_types=1);

namespace SyncGoPhant\Helper;

/**
 * Writes the files of a tar stream. Each entry carries PAX records:
 * SGP.expect (compare-and-swap: '-' absent, '*' any, or a hash), SGP.sha1
 * (verified after upload) and optionally SGP.lint. Symlink entries create
 * links. Results are reported per path.
 */
final class PutOp implements Operation
{
    public function run(Context $c, Params $p, Input $in, Sealer $out): void
    {
        $results = [];
        while (($e = Tar::next($in)) !== null) {
            $rel = $e['name'];
            $size = $e['size'];
            $expect = $e['pax']['SGP.expect'] ?? '';
            $want = $e['pax']['SGP.sha1'] ?? '';
            if ($e['type'] === '2') {
                Tar::skip($in, $size);
                $results[] = $c->store->putLink($rel, $e['link'], $expect, $want);
                continue;
            }
            if ($e['type'] !== '0' && $e['type'] !== "\0") {
                Tar::skip($in, $size);
                continue;
            }
            try {
                if ($expect === '' || $want === '') {
                    throw new HelperError('protocol', 'missing SGP.expect or SGP.sha1');
                }
                $abs = $c->paths->safe($rel);
                $c->paths->mkdirParents($rel);
                [$tmp, $fh] = Fs::tmpFor($abs);
            } catch (HelperError $err) {
                Tar::skip($in, $size);
                $results[] = Store::failure($rel, $err);
                continue;
            }
            $results[] = $this->receive($c, $in, $e['pax'], $rel, $abs, $tmp, $fh, $size, $expect, $want);
        }
        $in->drain();
        $out->header(['ok' => true, 'results' => $results]);
        $out->close();
    }

    /**
     * @param array<string, string> $pax
     * @param resource              $fh
     *
     * @return array<string, mixed>
     */
    private function receive(Context $c, Input $in, array $pax, string $rel, string $abs, string $tmp, $fh, int $size, string $expect, string $want): array
    {
        $ctx = hash_init('sha1');
        $left = $size;
        $writeOk = true;
        while ($left > 0) {
            $chunk = $in->read(min($left, 1048576));
            if ($chunk === '') {
                fclose($fh);
                @unlink($tmp);
                throw new HelperError('truncated', 'truncated tar data');
            }
            hash_update($ctx, $chunk);
            if ($writeOk && fwrite($fh, $chunk) !== strlen($chunk)) {
                $writeOk = false;
            }
            $left -= strlen($chunk);
        }
        fclose($fh);
        $in->readExact(strlen(Tar::pad($size)));
        $got = hash_final($ctx);
        if (!$writeOk) {
            @unlink($tmp);

            return ['path' => $rel, 'status' => 'error', 'code' => 'io', 'error' => 'write failed (disk full?)'];
        }
        if ($got !== $want) {
            @unlink($tmp);

            return ['path' => $rel, 'status' => 'error', 'code' => 'integrity', 'error' => 'hash mismatch after upload'];
        }
        if (!empty($pax['SGP.lint']) && ($lint = Linter::check($tmp)) !== null) {
            @unlink($tmp);

            return ['path' => $rel, 'status' => 'lint', 'code' => 'lint', 'error' => $lint];
        }
        try {
            $r = $c->store->commit($rel, $abs, $tmp, $expect, $got);
        } catch (HelperError $err) {
            @unlink($tmp);

            return array_merge(Store::failure($rel, $err), ['status' => 'error']);
        }
        $r['path'] = $rel;
        $r['hash'] = $got;

        return $r;
    }
}
