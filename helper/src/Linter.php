<?php

declare(strict_types=1);

namespace SyncGoPhant\Helper;

/**
 * PHP syntax check with the server's own parser (no exec needed).
 */
final class Linter
{
    public static function available(): bool
    {
        return function_exists('token_get_all') && defined('TOKEN_PARSE');
    }

    /**
     * Returns null if fine (or if linting is unavailable), else the error.
     */
    public static function check(string $file): ?string
    {
        if (!self::available()) {
            return null;
        }
        $code = @file_get_contents($file);
        if ($code === false) {
            return 'cannot read file for lint';
        }
        try {
            if (token_get_all($code, TOKEN_PARSE) === []) {
                return null; // empty file
            }
        } catch (\ParseError $e) {
            return 'PHP ' . PHP_VERSION . ' syntax error on line ' . $e->getLine() . ': ' . $e->getMessage();
        }

        return null;
    }
}
