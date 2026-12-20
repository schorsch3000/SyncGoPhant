<?php

declare(strict_types=1);

namespace SyncGoPhant\Helper;

/**
 * Constants of this helper release.
 */
final class Sgp
{
    /** Must equal helper.Version in the Go code: sgp and the helper are released together. */
    public const VERSION = '0.5.0';

    public const PROTOCOL = 1;

    /**
     * Versions of the self_update op this helper accepts. They only change when
     * updating itself changes, so a helper can be replaced by any sgp that speaks
     * one of them, whatever the helper version. The info op never changes.
     */
    public const UPDATE_PROTOCOLS = [1];

    public const MAX_FRAME = 1048576;

    /** Every file in the data dir starts with this, so it can't be downloaded. */
    public const GUARD = "<?php exit; ?>\n";

    public const CLOCK_SKEW = 300;

    public const TRASH_DAYS = 30;

    public const TRASH_ID = '/^[0-9]{8}-[0-9]{6}-[a-f0-9]{6}$/';
}
