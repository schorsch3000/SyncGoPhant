<?php

declare(strict_types=1);

namespace SyncGoPhant\Helper;

/**
 * Minimal ustar/PAX writer and reader for the file transfers.
 */
final class Tar
{
    private const MAX_OCTAL_SIZE = 8589934592;

    public static function octal(int $n, int $width): string
    {
        return str_pad(decoct($n), $width - 1, '0', STR_PAD_LEFT) . "\0";
    }

    public static function block(string $name, int $size, int $mode, int $mtime, string $type, string $link = ''): string
    {
        $h = str_pad(substr($name, 0, 100), 100, "\0")
            . self::octal($mode, 8) . self::octal(0, 8) . self::octal(0, 8)
            . self::octal($size, 12) . self::octal($mtime, 12)
            . '        ' . $type . str_pad(substr($link, 0, 100), 100, "\0")
            . "ustar\0" . '00' . str_repeat("\0", 32 + 32 + 8 + 8 + 155 + 12);
        $bytes = unpack('C*', $h);
        $sum = is_array($bytes) ? array_sum($bytes) : 0;

        return substr_replace($h, str_pad(decoct((int) $sum), 6, '0', STR_PAD_LEFT) . "\0 ", 148, 8);
    }

    public static function paxRecord(string $key, string $value): string
    {
        $body = ' ' . $key . '=' . $value . "\n";
        $len = strlen($body) + 1;
        while (strlen((string) $len) + strlen($body) !== $len) {
            $len = strlen((string) $len) + strlen($body);
        }

        return $len . $body;
    }

    /**
     * Header for a regular file, with PAX records for long names and huge sizes.
     */
    public static function header(string $name, int $size, int $mode, int $mtime): string
    {
        $out = '';
        $pax = '';
        if (strlen($name) > 100) {
            $pax .= self::paxRecord('path', $name);
        }
        if ($size >= self::MAX_OCTAL_SIZE) {
            $pax .= self::paxRecord('size', (string) $size);
        }
        if ($pax !== '') {
            $out .= self::block('PaxHeader', strlen($pax), 0644, $mtime, 'x');
            $out .= $pax . self::pad(strlen($pax));
        }

        return $out . self::block($name, $size >= self::MAX_OCTAL_SIZE ? 0 : $size, $mode, $mtime, '0');
    }

    public static function pad(int $size): string
    {
        $r = $size % 512;

        return $r === 0 ? '' : str_repeat("\0", 512 - $r);
    }

    /**
     * Reads the next entry header. Returns null at the end.
     *
     * @return array{name: string, size: int, mode: int, type: string, link: string, pax: array<string, string>}|null
     */
    public static function next(Input $in): ?array
    {
        $pax = [];
        while (true) {
            $h = $in->read(512);
            if ($h === '') {
                return null;
            }
            if (strlen($h) !== 512) {
                throw new HelperError('protocol', 'truncated tar header');
            }
            if ($h === str_repeat("\0", 512)) {
                return null;
            }
            $name = rtrim(substr($h, 0, 100), "\0");
            $prefix = rtrim(substr($h, 345, 155), "\0");
            if ($prefix !== '' && substr($h, 257, 5) === 'ustar') {
                $name = $prefix . '/' . $name;
            }
            $size = (int) octdec(trim(substr($h, 124, 12), " \0"));
            $mode = (int) octdec(trim(substr($h, 100, 8), " \0"));
            $type = $h[156];
            $link = rtrim(substr($h, 157, 100), "\0");
            if ($type === 'x' || $type === 'g') {
                $data = $in->readExact($size);
                $in->readExact(strlen(self::pad($size)));
                if ($type === 'x') {
                    $pax = self::parsePax($data);
                }
                continue;
            }
            if (isset($pax['path'])) {
                $name = $pax['path'];
            }
            if (isset($pax['size'])) {
                $size = (int) $pax['size'];
            }
            if (isset($pax['linkpath'])) {
                $link = $pax['linkpath'];
            }

            return ['name' => $name, 'size' => $size, 'mode' => $mode, 'type' => $type, 'link' => $link, 'pax' => $pax];
        }
    }

    /**
     * @return array<string, string>
     */
    private static function parsePax(string $data): array
    {
        $pax = [];
        $pos = 0;
        while ($pos < strlen($data)) {
            $sp = strpos($data, ' ', $pos);
            if ($sp === false) {
                break;
            }
            $len = (int) substr($data, $pos, $sp - $pos);
            if ($len <= 0) {
                break;
            }
            $rec = substr($data, $sp + 1, $len - ($sp - $pos) - 2);
            $eq = strpos($rec, '=');
            if ($eq !== false) {
                $pax[substr($rec, 0, $eq)] = substr($rec, $eq + 1);
            }
            $pos += $len;
        }

        return $pax;
    }

    /**
     * Skips an entry's data and padding.
     */
    public static function skip(Input $in, int $size): void
    {
        $left = $size + strlen(self::pad($size));
        while ($left > 0) {
            $c = $in->read(min($left, 1048576));
            if ($c === '') {
                throw new HelperError('truncated', 'truncated tar data');
            }
            $left -= strlen($c);
        }
    }
}
