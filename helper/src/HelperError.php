<?php

declare(strict_types=1);

namespace SyncGoPhant\Helper;

/**
 * An error reported to the client with a machine-readable code.
 */
final class HelperError extends \Exception
{
    public string $codeName;

    public function __construct(string $codeName, string $message)
    {
        parent::__construct($message);
        $this->codeName = $codeName;
    }
}
