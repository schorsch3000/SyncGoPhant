<?php

declare(strict_types=1);

namespace SyncGoPhant\Helper;

/**
 * Streams regular files as a tar archive. Missing paths and non-files are
 * left out; the client notices.
 */
final class GetOp implements Operation
{
    public function run(Context $c, Params $p, Input $in, Sealer $out): void
    {
        $paths = $c->paths;
        $list = $p->strings('paths');
        foreach ($list as $rel) {
            $paths->check($rel);
        }
        $out->header(['ok' => true]);
        if ($p->bool('gzip')) {
            $out->gzip(2);
        }
        foreach ($list as $rel) {
            $abs = $paths->abs($rel);
            if ($rel === '' || $paths->isReserved($abs)) {
                continue;
            }
            $st = @lstat($abs);
            if ($st === false || Fs::statType($st) !== 'f') {
                continue;
            }
            $fh = @fopen($abs, 'rb');
            if ($fh === false) {
                continue;
            }
            $st = fstat($fh);
            if ($st === false) {
                fclose($fh);
                continue;
            }
            $size = $st['size'];
            $out->write(Tar::header($rel, $size, $st['mode'] & 0777, $st['mtime']));
            $left = $size;
            while ($left > 0) {
                $chunk = fread($fh, min($left, 1048576));
                if ($chunk === false || $chunk === '') {
                    break;
                }
                $out->write($chunk);
                $left -= strlen($chunk);
            }
            // File shrank while reading: pad, the client detects the hash mismatch.
            while ($left > 0) {
                $n = min($left, 1048576);
                $out->write(str_repeat("\0", $n));
                $left -= $n;
            }
            fclose($fh);
            $out->write(Tar::pad($size));
        }
        $out->write(str_repeat("\0", 1024));
        $out->close();
    }
}
