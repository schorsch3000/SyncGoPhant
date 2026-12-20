<?php

declare(strict_types=1);

namespace SyncGoPhant\Helper;

/**
 * Keys: the ones in the helper file plus those added with `sgp key add`
 * (stored guarded in the data dir, so helper updates keep them). Keys in the
 * file win.
 */
final class Keys
{
    /**
     * Keys added to the data dir.
     *
     * @return array<string, string>
     */
    public static function added(string $dataDir): array
    {
        $out = [];
        foreach (GuardedFile::readJson($dataDir . '/keys.php') as $id => $k) {
            if (is_string($k)) {
                $out[(string) $id] = $k;
            }
        }

        return $out;
    }

    /**
     * @return array<string, string>
     */
    public static function all(Config $config): array
    {
        return $config->keys + self::added($config->dataPath());
    }

    /**
     * @param array<string, string> $keys
     */
    public static function write(Paths $paths, array $keys): void
    {
        if (!GuardedFile::write($paths->data . '/keys.php', Json::encode((object) $keys))) {
            throw new HelperError('io', 'cannot write keys');
        }
    }
}
