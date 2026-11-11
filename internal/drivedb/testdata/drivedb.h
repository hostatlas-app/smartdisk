/*
 * Shortened drivedb.h in smartmontools' format, for tests only.
 * Not the real database: names and presets are chosen to exercise the parser.
 */
const drive_settings builtin_knowndrives[] = {
  { "VERSION: 7.5/5706 2025-04-27 00:00:00 $Id: drivedb.h 5706 2025-04-27 00:00:00Z test $",
    "-", "-",
    "Version information",
    ""
  },
  { "DEFAULT",
    "-", "-",
    "Default settings",
    "-v 1,raw48,Raw_Read_Error_Rate "
    "-v 3,raw16(avg16),Spin_Up_Time "
    "-v 5,raw16(raw16),Reallocated_Sector_Ct "
    "-v 9,raw24(raw8),Power_On_Hours "
    "-v 10,raw48,Spin_Retry_Count,HDD " // drive-type suffix
    "-v 194,tempminmax,Temperature_Celsius "
    "-v 241,raw48,Total_LBAs_Written"
  },
  { "Western Digital Ultrastar (He10/12)", // comment with "quotes" and { braces }
    "WDC WD(80|100|120)E(DA|DB)Z-.*",
    "", "", ""
  },
  { "Seagate BarraCuda 3.5 (SMR)",
    "ST4000DM004-.*",
    "",
    "",
    "-v 9,msec24hour32 "
    "-v 188,raw16 -v 240,msec24hour32,Head_Flying_Hours"
  },
  { "Buggy SSD with firmware issue",
    "BUGGY SSD 1TB",
    "0009|0010",
    "This firmware may hang after 5184 hours.\nUpdate to 0011.",
    "-v 9,raw48:543210"
  },
  { "Buggy SSD (fixed firmware)",
    "BUGGY SSD 1TB",
    "",
    "",
    ""
  },
  { "Unsupported regex entry",
    "[[:alpha:]+",
    "", "", ""
  },
  { "USB: ; Realtek RTL9210",
    "0x0bda:0x9210",
    "",
    "",
    "-d sntrealtek"
  },
  { "USB: Samsung Portable SSD T7; ASMedia ASM2362",
    "0x04e8:0x(4001|61fb)",
    "",
    "",
    "-d sntasmedia"
  },
  { "USB: Western Digital; ",
    "0x1058:0x....",
    "",
    "",
    "-d sat"
  },
};
