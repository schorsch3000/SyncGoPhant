<?php

declare(strict_types=1);

namespace SyncGoPhant\Helper;

/**
 * Rejects requests outside the clock window and salts seen before.
 */
final class ReplayGuard
{
    public static function check(Paths $paths, string $salt, int $time): void
    {
        if (abs(time() - $time) > Sgp::CLOCK_SKEW) {
            throw new HelperError('clock', 'request time outside of allowed window (server time ' . time() . ')');
        }
        FileLock::with($paths, 'salts', static function () use ($paths, $salt): void {
            $file = $paths->data . '/salts.php';
            $salts = GuardedFile::readJson($file);
            $now = time();
            foreach ($salts as $s => $t) {
                if (!is_int($t) || $t < $now - 2 * Sgp::CLOCK_SKEW) {
                    unset($salts[$s]);
                }
            }
            $hex = bin2hex($salt);
            if (isset($salts[$hex])) {
                throw new HelperError('replay', 'replayed request');
            }
            $salts[$hex] = $now;
            GuardedFile::write($file, Json::encode($salts));
        });
    }
}
