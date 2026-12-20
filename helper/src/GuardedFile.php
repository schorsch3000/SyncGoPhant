<?php

declare(strict_types=1);

namespace SyncGoPhant\Helper;

/**
 * Files in the data dir: every one starts with Sgp::GUARD, so even in a
 * public directory nobody can download them.
 */
final class GuardedFile
{
    public static function read(string $file): ?string
    {
        $s = @file_get_contents($file);
        if ($s === false || strncmp($s, Sgp::GUARD, strlen(Sgp::GUARD)) !== 0) {
            return null;
        }

        return substr($s, strlen(Sgp::GUARD));
    }

    public static function write(string $file, string $data): bool
    {
        $tmp = $file . '.' . bin2hex(random_bytes(4)) . '.tmp.php';
        if (@file_put_contents($tmp, Sgp::GUARD . $data) === false || !@rename($tmp, $file)) {
            @unlink($tmp);

            return false;
        }

        return true;
    }

    /**
     * @return array<mixed>
     */
    public static function readJson(string $file): array
    {
        return Json::decodeArray(self::read($file));
    }
}
