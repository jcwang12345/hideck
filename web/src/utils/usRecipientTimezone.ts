// In-service US geographic area codes from the NANPA NPA Database, 2026-12-06.
// https://reports.nanpa.com/public/npa_report.csv
const areaGroups: ReadonlyArray<readonly [state: string, zone: string, areaCodes: string]> = [
  ['AK', 'AK', '907'],
  ['AL', 'C', '205 251 256 334 483 659 938'],
  ['AR', 'C', '327 479 501 870'],
  ['AS', 'UTC-11', '684'],
  ['AZ', 'M', '480 520 602 623 928'],
  ['CA', 'P',
    '209 213 279 310 323 341 350 357 369 408 415 424 442 510 530 559 562 619 626 628 650 657 ' +
    '661 669 707 714 738 747 760 805 818 820 831 837 840 858 909 916 925 949 951'],
  ['MP', '(UTC+10)', '670'],
  ['CO', 'M', '303 719 720 748 970 983'],
  ['CT', 'E', '203 475 860 959'],
  ['DC', 'E', '202 771'],
  ['DE', 'E', '302'],
  ['FL', 'E', '239 305 321 324 352 386 407 561 645 656 689 727 728 754 772 786 813 863 904 941 954'],
  ['FL', 'EC', '448 850'],
  ['GA', 'E', '229 404 470 478 678 706 762 770 912 943'],
  ['GU', '(UTC+10)', '671'],
  ['HI', '(UTC-10)', '808'],
  ['IA', 'C', '319 515 563 641 712'],
  ['ID', 'MP', '208'],
  ['ID', 'P', '986'],
  ['IL', 'C', '217 224 309 312 331 447 464 618 630 708 730 773 779 815 847 861 872'],
  ['IN', 'E', '260 317 463 765 930'],
  ['IN', 'EC', '219 574 812'],
  ['KS', 'C', '316 913'],
  ['KS', 'CM', '620 785'],
  ['KY', 'E', '502 859'],
  ['KY', 'EC', '270 364 606'],
  ['LA', 'C', '225 318 337 457 504 985'],
  ['MA', 'E', '339 351 413 508 617 774 781 857 978'],
  ['MD', 'E', '227 240 301 410 443 667'],
  ['ME', 'E', '207'],
  ['MI', 'E', '231 248 269 313 517 586 616 679 734 810 947 989'],
  ['MI', 'EC', '906'],
  ['MN', 'C', '218 320 507 612 651 763 924 952'],
  ['MO', 'C', '235 314 417 557 573 636 660 816 975'],
  ['MS', 'C', '228 471 601 662 769'],
  ['MT', 'M', '406'],
  ['NC', 'E', '252 336 472 704 743 828 910 919 980 984'],
  ['ND', 'CM', '701'],
  ['NE', 'C', '402 531'],
  ['NE', 'CM', '308'],
  ['NH', 'E', '603'],
  ['NJ', 'E', '201 551 609 640 732 848 856 862 908 973'],
  ['NM', 'M', '505 575'],
  ['NV', 'P', '702 725'],
  ['NV', 'PT/MT', '775'],
  ['NY', 'E',
    '212 315 329 332 347 363 465 516 518 585 607 624 631 646 680 716 718 838 845 914 917 929 ' +
    '934'],
  ['OH', 'E', '216 220 234 283 326 330 380 419 436 440 513 567 614 740 937'],
  ['OK', 'C', '405 539 572 580 918'],
  ['OR', 'MP', '458 541'],
  ['OR', 'P', '503 971'],
  ['PA', 'E', '215 223 267 272 412 445 484 570 582 610 717 724 814 835 878'],
  ['PR', 'A', '787 939'],
  ['RI', 'E', '401'],
  ['SC', 'E', '803 821 839 843 854 864'],
  ['SD', 'CM', '605'],
  ['TN', 'C', '615 629 731 901'],
  ['TN', 'E', '865'],
  ['TN', 'EC', '423 729 931'],
  ['TX', 'C',
    '210 214 254 281 325 346 361 409 430 432 469 512 621 682 713 726 737 806 817 830 832 903 ' +
    '936 940 945 956 972 979'],
  ['TX', 'CM', '915'],
  ['UT', 'M', '385 435 801'],
  ['VA', 'E', '276 434 540 571 686 703 757 804 826 948'],
  ['VI', 'A', '340'],
  ['VT', 'E', '802'],
  ['WA', 'P', '206 253 360 425 509 564'],
  ['WI', 'C', '262 274 353 414 534 608 715 920'],
  ['WV', 'E', '304 681'],
  ['WY', 'M', '307'],
]

const eastern = 'America/New_York'
const central = 'America/Chicago'
const mountain = 'America/Denver'
const pacific = 'America/Los_Angeles'
const timezonesByBand: Readonly<Record<string, readonly string[]>> = {
  E: [eastern],
  C: [central],
  M: [mountain],
  P: [pacific],
  EC: [eastern, central],
  CM: [central, mountain],
  MP: [mountain, pacific],
  'PT/MT': [pacific, mountain],
  AK: ['America/Anchorage', 'America/Adak'],
  '(UTC-10)': ['Pacific/Honolulu'],
  'UTC-11': ['Pacific/Pago_Pago'],
}

// NANPA's zone letters do not encode local daylight-saving exceptions.
const areaExceptions: Readonly<Record<string, readonly string[]>> = {
  '208': ['America/Boise', pacific],
  '986': ['America/Boise', pacific],
  '340': ['America/St_Thomas'],
  '480': ['America/Phoenix'],
  '520': ['America/Phoenix'],
  '602': ['America/Phoenix'],
  '623': ['America/Phoenix'],
  '670': ['Pacific/Saipan'],
  '671': ['Pacific/Guam'],
  '787': ['America/Puerto_Rico'],
  '928': ['America/Phoenix', mountain],
  '939': ['America/Puerto_Rico'],
}

const areas = new Map(areaGroups.flatMap(([state, band, codes]) =>
  codes.split(' ').map(code => [code, { state, timezones: areaExceptions[code] ?? timezonesByBand[band] ?? [] }] as const)
))

export function suggestUsRecipientTimezone(raw: string) {
  const compact = raw.trim().replace(/[\s().-]/g, '')
  const areaNumber = /^(?:(?:\+|00)?1)?([2-9]\d{2}[2-9]\d{6})$/.exec(compact)?.[1]
  if (!areaNumber) return null

  const areaCode = areaNumber.slice(0, 3)
  const area = areas.get(areaCode)
  const timezones = area?.timezones ?? []
  const recommendedTimezone = timezones.length === 1 ? timezones[0] : ''
  return { phone: '+1' + areaNumber, areaCode, state: area?.state ?? '', timezones, recommendedTimezone }
}
