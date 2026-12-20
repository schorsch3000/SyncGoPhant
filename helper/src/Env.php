<?php

declare(strict_types=1);

namespace SyncGoPhant\Helper;

/**
 * The PHP and web server environment.
 */
final class Env
{
    /**
     * Converts php.ini sizes like "8M" to bytes.
     */
    public static function iniBytes(string $v): int
    {
        $v = trim($v);
        if ($v === '') {
            return 0;
        }
        $n = (float) $v;
        switch (strtolower(substr($v, -1))) {
            case 'g':
                $n *= 1024;
                // no break
            case 'm':
                $n *= 1024;
                // no break
            case 'k':
                $n *= 1024;
        }

        return (int) $n;
    }

    public static function ini(string $name): string
    {
        $v = ini_get($name);

        return $v === false ? '' : $v;
    }

    public static function server(string $name): string
    {
        $v = $_SERVER[$name] ?? '';

        return is_scalar($v) ? (string) $v : '';
    }

    public static function isHttps(): bool
    {
        $https = strtolower(self::server('HTTPS'));
        if ($https !== '' && $https !== 'off') {
            return true;
        }
        if ((int) self::server('SERVER_PORT') === 443) {
            return true;
        }

        return strtolower(self::server('HTTP_X_FORWARDED_PROTO')) === 'https';
    }

    /**
     * Answers like a missing page: unauthenticated requests learn nothing.
     *
     * @return never
     */
    public static function notFound(): void
    {
        if (!headers_sent()) {
            http_response_code(404);
            header('Content-Type: text/html; charset=utf-8');
        }
        echo "<!DOCTYPE html>\n<html><head><title>404 Not Found</title></head><body><h1>Not Found</h1></body></html>\n";
        exit;
    }
}
