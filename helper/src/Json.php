<?php

declare(strict_types=1);

namespace SyncGoPhant\Helper;

final class Json
{
    /**
     * @param mixed $v
     */
    public static function encode($v): string
    {
        $s = json_encode($v, JSON_UNESCAPED_SLASHES | JSON_UNESCAPED_UNICODE | JSON_INVALID_UTF8_SUBSTITUTE);

        return $s === false ? 'null' : $s;
    }

    /**
     * Decodes a JSON object/array; anything else yields [].
     *
     * @return array<mixed>
     */
    public static function decodeArray(?string $s): array
    {
        if ($s === null) {
            return [];
        }
        $v = json_decode($s, true);

        return is_array($v) ? $v : [];
    }
}
